package engine

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"
)

// S3 a kompatibilní (AWS, Backblaze B2, Wasabi, Cloudflare R2, MinIO…). Cesta = /bucket/klíč;
// složky jsou prefixy. Čtení s Range → segmenty a navázání stahování jako u SFTP. Nahrávání
// jedním proudem (multipart) bez navázání. Kontrola: ETag = MD5 u objektů nahraných vcelku,
// jinak vzorky.

func init() { minio.MaxRetry = 1 } // opakování řídí jádro (navazování, hlídač toku)

type s3FS struct {
	cl     *minio.Client
	core   minio.Core
	region string
	ctx    context.Context
	cancel context.CancelFunc
}

func dialS3(ctx context.Context, s Server, sec Secrets, hk *hostKeys, tm timeouts) (*Conn, error) {
	secret, err := sec.Get(s.ID)
	if errors.Is(err, ErrLocked) {
		return nil, err
	}
	host, secure := s.Host, true
	if h, ok := strings.CutPrefix(host, "http://"); ok {
		host, secure = h, false
	}
	host = strings.TrimSuffix(strings.TrimPrefix(host, "https://"), "/")
	endpoint := host
	if s.Port != 0 {
		endpoint = net.JoinHostPort(host, strconv.Itoa(s.Port))
	}
	k := &sockets{tm: tm, tr: &traffic{}}
	label := s.User + "@" + endpoint
	hostport := endpoint
	if s.Port == 0 {
		hostport = net.JoinHostPort(host, map[bool]string{true: "443", false: "80"}[secure])
	}
	tr := &http.Transport{
		DialContext: func(ctx context.Context, _, a string) (net.Conn, error) {
			return k.dial(ctx, label, a, true)
		},
		TLSClientConfig:     hk.tlsConfig(host, hostport),
		TLSHandshakeTimeout: tm.dial,
		MaxIdleConnsPerHost: 4,
		IdleConnTimeout:     30 * time.Second,
		DisableCompression:  true,
	}
	cl, err := minio.New(endpoint, &minio.Options{Creds: credentials.NewStaticV4(s.User, secret, ""), Secure: secure,
		Transport: tr, Region: s.Region})
	if err != nil {
		return nil, fatal(fmt.Errorf("S3: %w", err))
	}
	cctx, cancel := context.WithCancel(context.Background())
	f := &s3FS{cl: cl, core: minio.Core{Client: cl}, region: s.Region, ctx: cctx, cancel: cancel}
	// ověření přístupu: kořenová složka (bucket z cesty), jinak seznam bucketů
	t := time.AfterFunc(tm.dial+10*time.Second, k.closeAll)
	stop := context.AfterFunc(ctx, k.closeAll)
	// klíč omezený na jeden bucket (B2, R2…) seznam bucketů nesmí → ověřit bucket z výchozí složky
	root := "/"
	if b, _ := s3split(s.RemoteDir); b != "" {
		root = "/" + b
	}
	if root == "/" {
		_, err = cl.ListBuckets(cctx)
	} else {
		_, err = f.Stat(root)
	}
	err = s3Err("přihlášení", root, err)
	stop()
	timedOut := !t.Stop()
	if err != nil {
		cancel()
		k.closeAll()
		var uh *UnknownHostError
		if errors.As(err, &uh) {
			return nil, uh
		}
		if errors.Is(err, os.ErrPermission) {
			return nil, fatal(errors.New("přístup odmítnut – zkontroluj klíč (Access key / Secret key), případně oprávnění klíče"))
		}
		if errors.Is(err, os.ErrNotExist) {
			return nil, fatal(fmt.Errorf("kořenová složka %s neexistuje", root))
		}
		if timedOut {
			err = fmt.Errorf("server neodpověděl do %v: %w", tm.dial+10*time.Second, err)
		}
		if ctx.Err() == nil {
			logf("S3 k %s selhalo: %v", label, err)
		}
		return nil, err
	}
	if tm.primary && tm.result != nil {
		tm.result(nil)
	}
	logf("připojeno %s (S3)", label)
	c := newConn(s, label, tm, k)
	c.FS = f
	return c, nil
}

func s3Err(op, p string, err error) error {
	if err == nil {
		return nil
	}
	var uh *UnknownHostError
	if errors.As(err, &uh) {
		return uh
	}
	r := minio.ToErrorResponse(err)
	switch r.Code {
	case "NoSuchKey", "NoSuchBucket", "NotFound":
		return notExist(op, p)
	case "AccessDenied", "InvalidAccessKeyId", "SignatureDoesNotMatch", "AllAccessDisabled", "InvalidToken", "Unauthorized":
		return denied(op, p)
	case "BucketAlreadyOwnedByYou", "BucketAlreadyExists":
		return &os.PathError{Op: op, Path: p, Err: os.ErrExist}
	case "EntityTooLarge", "QuotaExceeded":
		return fatal(fmt.Errorf("%s %s: %s", op, p, r.Message))
	}
	switch r.StatusCode {
	case 404:
		return notExist(op, p)
	case 401, 403:
		return denied(op, p)
	}
	return fmt.Errorf("%s %s: %w", op, p, err)
}

// split: /bucket/klíč → bucket, klíč (klíč bez úvodního /).
func s3split(p string) (bucket, key string) {
	p = strings.TrimPrefix(path.Clean("/"+p), "/")
	bucket, key, _ = strings.Cut(p, "/")
	return
}

func (f *s3FS) Getwd() (string, error) { return "/", nil }

func (f *s3FS) ReadDir(p string) ([]os.FileInfo, error) {
	b, key := s3split(p)
	if b == "" {
		l, err := f.cl.ListBuckets(f.ctx)
		if err != nil {
			return nil, s3Err("výpis", p, err)
		}
		var out []os.FileInfo
		for _, x := range l {
			out = append(out, &finfo{name: x.Name, dir: true, mtime: x.CreationDate})
		}
		return out, nil
	}
	prefix := ""
	if key != "" {
		prefix = key + "/"
	}
	var out []os.FileInfo
	n := 0
	for o := range f.cl.ListObjects(f.ctx, b, minio.ListObjectsOptions{Prefix: prefix}) {
		if o.Err != nil {
			return nil, s3Err("výpis", p, o.Err)
		}
		n++
		name := strings.TrimPrefix(o.Key, prefix)
		if name == "" {
			continue // značka složky samotné
		}
		if strings.HasSuffix(name, "/") {
			out = append(out, &finfo{name: strings.TrimSuffix(name, "/"), dir: true})
			continue
		}
		out = append(out, &finfo{name: name, size: o.Size, mtime: o.LastModified})
	}
	if n == 0 && key != "" { // prázdný výpis: neexistuje, nebo prázdná „složka“ bez značky
		if _, err := f.Stat(p); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func (f *s3FS) Stat(p string) (os.FileInfo, error) {
	b, key := s3split(p)
	name := path.Base(path.Clean("/" + p))
	if b == "" {
		return &finfo{name: "/", dir: true}, nil
	}
	if key == "" {
		ok, err := f.cl.BucketExists(f.ctx, b)
		if err != nil {
			return nil, s3Err("stat", p, err)
		}
		if !ok {
			return nil, notExist("stat", p)
		}
		return &finfo{name: name, dir: true}, nil
	}
	o, err := f.cl.StatObject(f.ctx, b, key, minio.StatObjectOptions{})
	if err == nil {
		return &finfo{name: name, size: o.Size, mtime: o.LastModified}, nil
	}
	if e := s3Err("stat", p, err); !errors.Is(e, os.ErrNotExist) {
		return nil, e
	}
	// složka = existuje něco s prefixem klíč/
	for o := range f.cl.ListObjects(f.ctx, b, minio.ListObjectsOptions{Prefix: key + "/", MaxKeys: 1}) {
		if o.Err != nil {
			return nil, s3Err("stat", p, o.Err)
		}
		return &finfo{name: name, dir: true}, nil
	}
	return nil, notExist("stat", p)
}

func (f *s3FS) Lstat(p string) (os.FileInfo, error) { return f.Stat(p) }

func (f *s3FS) Mkdir(p string) error {
	b, key := s3split(p)
	if key == "" {
		return s3Err("mkdir", p, f.cl.MakeBucket(f.ctx, b, minio.MakeBucketOptions{Region: f.region}))
	}
	if _, err := f.Stat(p); err == nil {
		return &os.PathError{Op: "mkdir", Path: p, Err: os.ErrExist}
	}
	_, err := f.cl.PutObject(f.ctx, b, key+"/", strings.NewReader(""), 0, minio.PutObjectOptions{})
	return s3Err("mkdir", p, err)
}

func (f *s3FS) MkdirAll(p string) error {
	b, _ := s3split(p)
	if b == "" {
		return nil
	}
	// „složky“ v S3 vznikají samy s klíčem; stačí, že existuje bucket
	_, err := f.Stat("/" + b)
	return err
}

func (f *s3FS) copyObj(from, to string) error {
	fb, fk := s3split(from)
	tb, tk := s3split(to)
	dst, src := minio.CopyDestOptions{Bucket: tb, Object: tk}, minio.CopySrcOptions{Bucket: fb, Object: fk}
	o, err := f.cl.StatObject(f.ctx, fb, fk, minio.StatObjectOptions{})
	if err != nil {
		return s3Err("kopie", from, err)
	}
	if o.Size > 5<<30 { // jednorázová kopie má strop 5 GB → po částech na serveru
		_, err = f.cl.ComposeObject(f.ctx, dst, src)
	} else {
		_, err = f.cl.CopyObject(f.ctx, dst, src)
	}
	return s3Err("kopie", from, err)
}

func (f *s3FS) Rename(from, to string) error {
	if _, err := f.Stat(to); err == nil {
		return fmt.Errorf("%s už existuje", path.Base(to))
	}
	return f.PosixRename(from, to)
}

// PosixRename: S3 přejmenovat neumí → kopie na serveru + smazání (složka = všechno s prefixem).
func (f *s3FS) PosixRename(from, to string) error {
	fi, err := f.Stat(from)
	if err != nil {
		return err
	}
	if !fi.IsDir() {
		if err := f.copyObj(from, to); err != nil {
			return err
		}
		return f.Remove(from)
	}
	fb, fk := s3split(from)
	if fk == "" {
		return fmt.Errorf("bucket nejde přejmenovat: %w", ErrUnsupported)
	}
	for o := range f.cl.ListObjects(f.ctx, fb, minio.ListObjectsOptions{Prefix: fk + "/", Recursive: true}) {
		if o.Err != nil {
			return s3Err("přejmenování", from, o.Err)
		}
		rel := strings.TrimPrefix(o.Key, fk+"/")
		if err := f.copyObj("/"+fb+"/"+o.Key, path.Join(to, rel)+map[bool]string{true: "/"}[strings.HasSuffix(rel, "/") || rel == ""]); err != nil {
			return err
		}
		if err := f.cl.RemoveObject(f.ctx, fb, o.Key, minio.RemoveObjectOptions{}); err != nil {
			return s3Err("přejmenování", from, err)
		}
	}
	return nil
}

func (f *s3FS) Chmod(string, os.FileMode) error            { return ErrUnsupported }
func (f *s3FS) Truncate(string, int64) error               { return ErrUnsupported }
func (f *s3FS) Chtimes(string, time.Time, time.Time) error { return nil }

func (f *s3FS) Remove(p string) error {
	b, key := s3split(p)
	if key == "" {
		return s3Err("mazání", p, f.cl.RemoveBucket(f.ctx, b))
	}
	if _, err := f.cl.StatObject(f.ctx, b, key, minio.StatObjectOptions{}); err != nil {
		if e := s3Err("mazání", p, err); errors.Is(e, os.ErrNotExist) {
			// složka: smazat značku (obsah musí být prázdný – jinak RemoveAll)
			return s3Err("mazání", p, f.cl.RemoveObject(f.ctx, b, key+"/", minio.RemoveObjectOptions{}))
		} else {
			return e
		}
	}
	return s3Err("mazání", p, f.cl.RemoveObject(f.ctx, b, key, minio.RemoveObjectOptions{}))
}

func (f *s3FS) RemoveAll(p string) error {
	b, key := s3split(p)
	if key != "" {
		if fi, err := f.Stat(p); err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return nil
			}
			return err
		} else if !fi.IsDir() {
			return f.Remove(p)
		}
	}
	prefix := ""
	if key != "" {
		prefix = key + "/"
	}
	for o := range f.cl.ListObjects(f.ctx, b, minio.ListObjectsOptions{Prefix: prefix, Recursive: true}) {
		if o.Err != nil {
			return s3Err("mazání", p, o.Err)
		}
		if err := f.cl.RemoveObject(f.ctx, b, o.Key, minio.RemoveObjectOptions{}); err != nil {
			return s3Err("mazání", p, err)
		}
	}
	if key == "" {
		return s3Err("mazání", p, f.cl.RemoveBucket(f.ctx, b))
	}
	return nil
}

func (f *s3FS) Walk(root string) Walker         { return newWalker(f, root) }
func (f *s3FS) FreeSpace(string) (int64, error) { return 0, ErrUnsupported }
func (f *s3FS) Caps() Caps                      { return protoCaps("s3") }

func (f *s3FS) Close() error {
	f.cancel()
	return nil
}

// Hash: ETag je MD5 obsahu jen u objektu nahraného vcelku (ne multipart „…-N“, ne SSE-KMS).
func (f *s3FS) Hash(p string) (string, string, error) {
	b, key := s3split(p)
	o, err := f.cl.StatObject(f.ctx, b, key, minio.StatObjectOptions{})
	if err != nil {
		return "", "", s3Err("kontrola", p, err)
	}
	et := strings.Trim(o.ETag, `"`)
	if len(et) == 32 && !strings.Contains(et, "-") && parseHash(et, "md5", false) != "" {
		return "md5", et, nil
	}
	return "", "", ErrUnsupported
}

func (f *s3FS) Open(p string) (RFile, error) {
	fi, err := f.Stat(p)
	if err != nil {
		return nil, err
	}
	if fi.IsDir() {
		return nil, fmt.Errorf("%s je složka", p)
	}
	b, key := s3split(p)
	return &rangeFile{fi: fi, open: func(off int64) (io.ReadCloser, error) {
		if off >= fi.Size() {
			return io.NopCloser(strings.NewReader("")), nil
		}
		var o minio.GetObjectOptions
		if off > 0 {
			o.SetRange(off, 0)
		}
		rc, _, _, err := f.core.GetObject(f.ctx, b, key, o)
		if err != nil {
			return nil, s3Err("čtení", p, err)
		}
		return rc, nil
	}}, nil
}

// Create: multipart nahrávání proudem (části 16 MB v paměti); objekt vznikne až po dokončení.
func (f *s3FS) Create(p string, _ bool) (WFile, error) {
	b, key := s3split(p)
	if key == "" {
		return nil, fmt.Errorf("soubor musí být v bucketu: %w", ErrUnsupported)
	}
	return newPipeWriter(func(body io.Reader) error {
		_, err := f.cl.PutObject(f.ctx, b, key, body, -1, minio.PutObjectOptions{PartSize: 16 << 20, ContentType: "application/octet-stream"})
		return s3Err("nahrávání", p, err)
	}), nil
}
