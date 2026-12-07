//go:build !embed_cloudflared

package tunnel

func embeddedCloudflaredGzip() []byte { return nil }
