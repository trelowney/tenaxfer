package engine

import (
	"context"
)

func dialOther(ctx context.Context, s Server, sec Secrets, hk *hostKeys, tm timeouts) (*Conn, error) {
	switch s.Proto {
	case "ftp", "ftps", "ftpsi":
		return dialFTP(ctx, s, sec, hk, tm)
	case "dav", "davs":
		return dialDAV(ctx, s, sec, hk, tm)
	case "smb":
		return dialSMB(ctx, s, sec, hk, tm)
	case "s3":
		return dialS3(ctx, s, sec, hk, tm)
	case "azure":
		return dialAzure(ctx, s, sec, hk, tm)
	case "mega":
		return dialMEGA(ctx, s, sec, hk, tm)
	case "rclone":
		return dialRclone(ctx, s, sec, hk, tm)
	case "nntps", "nntp":
		return dialNNTP(ctx, s, sec, hk, tm)
	case "http":
		return dialHTTP(ctx, s, sec, hk, tm)
	}
	return nil, fatal(Errf("unknown server type %q", s.Proto))
}
