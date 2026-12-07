package megac

// Additions for Tenaxfer: random-access reads (resume after an outage from any offset), MEGA's own file
// MAC computed over a local file (verification after a transfer), node identity.

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
)

// URL: the temporary download address of the file's encrypted data; GET <URL>/<start>-<end> returns a range.
func (d *Download) URL() string { return d.resourceUrl }

// Size: the file's size as the server reported it for this download.
func (d *Download) Size() int64 {
	d.mutex.Lock()
	defer d.mutex.Unlock()
	if len(d.chunks) == 0 {
		return 0
	}
	c := d.chunks[len(d.chunks)-1]
	return c.position + int64(c.size)
}

// Decrypter: the AES-CTR stream that decrypts the file's data starting at byte off (any offset).
func (d *Download) Decrypter(off int64) (cipher.Stream, error) {
	ctr, err := bytes_to_a32(d.src.meta.iv)
	if err != nil {
		return nil, err
	}
	blk := uint64(off) / 16
	ctr[2], ctr[3] = uint32(blk>>32), uint32(blk)
	iv, err := a32_to_bytes(ctr)
	if err != nil {
		return nil, err
	}
	s := cipher.NewCTR(d.aes_block, iv)
	if skip := int(off % 16); skip > 0 {
		b := make([]byte, skip)
		s.XORKeyStream(b, b)
	}
	return s, nil
}

// MetaMAC: the file's MAC (8 bytes) as stored in its key – what FileMAC of the same data must give.
func (n *Node) MetaMAC() []byte {
	n.fs.mutex.Lock()
	defer n.fs.mutex.Unlock()
	return append([]byte(nil), n.meta.mac...)
}

// FileMAC: MEGA's condensed MAC of plain data r (size bytes) under node n's key – compare with n.MetaMAC().
func (n *Node) FileMAC(r io.Reader, size int64) ([]byte, error) {
	n.fs.mutex.Lock()
	key, nonce := append([]byte(nil), n.meta.key...), append([]byte(nil), n.meta.iv...)
	n.fs.mutex.Unlock()
	return FileMAC(key, nonce, r, size)
}

// FileMAC: the MAC MEGA stores for a file – per chunk a CBC-MAC (IV = nonce‖nonce), the chunk MACs chained
// by CBC with a zero IV, condensed to 8 bytes. Same chunk boundaries as uploads and downloads.
func FileMAC(key, nonce []byte, r io.Reader, size int64) ([]byte, error) {
	blk, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	t, err := bytes_to_a32(nonce)
	if err != nil || len(t) < 2 {
		return nil, errors.New("bad file nonce")
	}
	iv, err := a32_to_bytes([]uint32{t[0], t[1], t[0], t[1]})
	if err != nil {
		return nil, err
	}
	macData := make([]byte, 16)
	macEnc := cipher.NewCBCEncrypter(blk, zero_iv)
	block := make([]byte, 16)
	for _, c := range getChunkSizes(size) {
		buf := make([]byte, c.size)
		if _, err := io.ReadFull(r, buf); err != nil {
			return nil, err
		}
		enc := cipher.NewCBCEncrypter(blk, iv)
		p := paddnull(buf, 16)
		for i := 0; i < len(p); i += 16 {
			enc.CryptBlocks(block, p[i:i+16])
		}
		macEnc.CryptBlocks(macData, block)
	}
	if size == 0 {
		return nil, errors.New("an empty file has no MAC")
	}
	tm, err := bytes_to_a32(macData)
	if err != nil {
		return nil, err
	}
	return a32_to_bytes([]uint32{tm[0] ^ tm[1], tm[2] ^ tm[3]})
}

// SameMAC: constant comparison helper for callers.
func SameMAC(a, b []byte) bool { return len(a) == 8 && bytes.Equal(a, b) }

// IsDir: a folder (or one of the roots).
func (n *Node) IsDir() bool { return n.GetType() != FILE }

// Parent: the folder the node is in (nil for a root).
func (n *Node) Parent() *Node {
	n.fs.mutex.Lock()
	defer n.fs.mutex.Unlock()
	return n.parent
}

// SetHTTPS: data transfers over https (default http – the data is encrypted anyway, but https hides what is transferred).
func (m *Mega) SetHTTPS(on bool) *Mega { m.config.https = on; return m }

// SetRetries: API call retries (the engine retries transfers itself).
func (m *Mega) SetRetries(n int) *Mega { m.config.retries = n; m.retries = n; return m }

// Root: the Cloud Drive root.
func (m *Mega) Root() *Node { return m.FS.GetRoot() }

// PutChunk: encrypts and sends chunk id over cl in ONE attempt (the engine handles retries and outages);
// chunks may be sent concurrently and in any order. Updates the upload's MAC.
func (u *Upload) PutChunk(ctx context.Context, cl *http.Client, id int, chunk []byte) error {
	start, size, err := u.ChunkLocation(id)
	if err != nil {
		return err
	}
	if len(chunk) != size {
		return errors.New("upload chunk is wrong size")
	}
	ctr, err := bytes_to_a32(u.kiv)
	if err != nil {
		return err
	}
	blk := uint64(start) / 16
	ctr[2], ctr[3] = uint32(blk>>32), uint32(blk)
	iv, err := a32_to_bytes(ctr)
	if err != nil {
		return err
	}
	enc := cipher.NewCBCEncrypter(u.aes_block, u.iv)
	mac := make([]byte, 16)
	p := paddnull(chunk, 16)
	for i := 0; i < len(p); i += 16 {
		copy(mac, p[i:i+16])
		enc.CryptBlocks(mac, mac)
	}
	data := make([]byte, len(chunk))
	cipher.NewCTR(u.aes_block, iv).XORKeyStream(data, chunk)
	req, err := http.NewRequestWithContext(ctx, "POST", fmt.Sprintf("%s/%d", u.uploadUrl, start), bytes.NewReader(data))
	if err != nil {
		return err
	}
	req.ContentLength = int64(len(data))
	resp, err := cl.Do(req)
	if err != nil {
		return stripURL(err) // the upload URL is a capability
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4096))
	resp.Body.Close()
	if err != nil {
		return err
	}
	if resp.StatusCode != 200 {
		return &HTTPError{Status: resp.StatusCode, Text: resp.Status}
	}
	if len(body) > 0 && body[0] == '-' { // a negative number = MEGA error code
		var code int
		if _, e := fmt.Sscanf(string(body), "%d", &code); e == nil {
			return parseError(ErrorMsg(code))
		}
	}
	u.mutex.Lock()
	if len(body) > 0 {
		u.completion_handle = body
	}
	u.chunk_macs[id] = mac
	u.mutex.Unlock()
	return nil
}

// HTTPError: a data server answered with a non-200 status (509 = transfer quota exceeded).
type HTTPError struct {
	Status int
	Text   string
}

func (e *HTTPError) Error() string { return "HTTP " + e.Text }

// SetAPIUrl: another API server (tests).
func (m *Mega) SetAPIUrl(u string) *Mega { m.config.SetAPIUrl(u); m.baseurl = u; return m }

// stripURL: a *url.Error names the request URL (with the session id, or a temporary data address) → only its cause.
func stripURL(err error) error {
	var ue *url.Error
	if errors.As(err, &ue) {
		return fmt.Errorf("%s: %w", ue.Op, ue.Err)
	}
	return err
}

// safeProcess: one malformed event from the server is logged and skipped – it must not stop the event poller.
func safeProcess(fn func([]byte) error, ev []byte) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("malformed event: %v", r)
		}
	}()
	return fn(ev)
}

// reqID: the "i" of this session's changes (see Mega.clientID).
func (m *Mega) reqID() (string, error) {
	if m.clientID != "" {
		return m.clientID, nil
	}
	return randString(10)
}

// ownEvent: an event caused by this session's own request (already applied to the tree).
func (m *Mega) ownEvent(ev []byte) bool {
	var x struct {
		I string `json:"i"`
	}
	return m.clientID != "" && json.Unmarshal(ev, &x) == nil && x.I == m.clientID
}
