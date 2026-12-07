//go:build embed_cloudflared

package tunnel

import _ "embed"

//go:embed embedded/cloudflared.gz
var embeddedCloudflaredData []byte

func embeddedCloudflaredGzip() []byte { return embeddedCloudflaredData }
