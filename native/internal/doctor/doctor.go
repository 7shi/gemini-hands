package doctor

import (
	stderrors "errors"
	"fmt"
	"os"
	"strings"

	"github.com/luckfu/gemini-hands/native/internal/config"
	"github.com/luckfu/gemini-hands/native/internal/i18n"
	"github.com/luckfu/gemini-hands/native/internal/instance"
	"github.com/luckfu/gemini-hands/native/internal/setup"
	"github.com/luckfu/gemini-hands/native/internal/tunnel"
)

// Report matches `gemini-hands doctor`.
func Report() (int, string) {
	cfg, err := config.Load()
	if err != nil {
		return 1, err.Error()
	}
	i18n.ApplyConfig(cfg.Language)
	endpoint := config.ResolveEndpoint(cfg)
	lines := []string{
		i18n.T("doctor.connect", map[string]any{"connect": endpoint.Connect}),
	}
	lines = append(lines, setup.ClientLines(cfg)...)
	lines = append(lines,
		i18n.T("doctor.stdio", nil),
		"  gemini-hands stdio",
		i18n.T("doctor.change", nil),
		i18n.T("doctor.password", nil),
	)
	if live := instance.Find(&cfg); live != nil {
		lines = append(lines, "", instance.Format(*live))
	}
	notes, errors := checks(endpoint)
	if len(notes)+len(errors) > 0 {
		lines = append(lines, "")
		lines = append(lines, notes...)
		lines = append(lines, errors...)
	}
	code := 0
	if len(errors) > 0 {
		code = 1
	}
	return code, strings.Join(lines, "\n")
}

func checks(endpoint config.Endpoint) (notes, errors []string) {
	switch endpoint.Connect {
	case "tailscale":
		if tunnel.FindTailscale() == "" {
			return nil, []string{i18n.T("doctor.missing_tailscale", map[string]any{"install": i18n.T("install.tailscale", nil)})}
		}
		notes = []string{i18n.T("doctor.funnel_auto", nil)}
		if found := setup.DetectPublicURL("tailscale"); found != "" {
			notes = append(notes, i18n.T("doctor.funnel_current", map[string]any{"url": found}))
		} else {
			notes = append(notes, i18n.T("doctor.funnel_none", nil))
		}
	case "cloudflare":
		settings, cfErr := tunnel.LoadCloudflareSettings()
		if cfErr != nil && !stderrors.Is(cfErr, tunnel.ErrSettingsNotFound) {
			return nil, []string{cfErr.Error()}
		}
		cf := tunnel.FindCloudflared()
		if settings.Token != "" {
			domain := endpoint.PublicBaseURL
			if domain == "" {
				domain = "(auto-detect from Cloudflare ingress on start)"
			}
			notes = append(notes, fmt.Sprintf("Cloudflare Named Tunnel: %s (%s)", settings.TunnelID, domain))
		} else if endpoint.PublicBaseURL != "" && !strings.Contains(endpoint.PublicBaseURL, "trycloudflare.com") {
			notes = append(notes, i18n.T("doctor.named_host", nil))
		} else {
			notes = append(notes, i18n.T("doctor.trycloudflare", nil))
		}
		proto := settings.Protocol
		if envProto := strings.TrimSpace(os.Getenv("GEMINI_HANDS_TUNNEL_PROTOCOL")); envProto != "" {
			proto = envProto + " (from GEMINI_HANDS_TUNNEL_PROTOCOL)"
		} else if proto == "" {
			proto = "auto"
		}
		notes = append(notes, "Cloudflare protocol: "+proto)
		if settings.Proxy != "" {
			notes = append(notes, "Cloudflare proxy: "+tunnel.MaskProxyURL(settings.Proxy))
		} else if envProxy, envName := tunnel.ResolveEnvProxy(); envProxy != "" {
			notes = append(notes, fmt.Sprintf("Cloudflare proxy: %s (from %s)", tunnel.MaskProxyURL(envProxy), envName))
		}
		if settings.BearerToken != "" {
			notes = append(notes, "Static Bearer token: "+tunnel.MaskSecret(settings.BearerToken)+" (enabled alongside OAuth)")
		}
		if cf.Path != "" {
			ver := tunnel.CloudflaredVersion(cf.Path)
			if ver != "" {
				notes = append(notes, fmt.Sprintf("cloudflared: %s (source=%s, %s)", cf.Path, cf.Source, ver))
			} else {
				notes = append(notes, fmt.Sprintf("cloudflared: %s (source=%s)", cf.Path, cf.Source))
			}
		} else {
			notes = append(notes, fmt.Sprintf("cloudflared: auto-downloads to %s on serve", tunnel.ManagedCloudflaredPath()))
		}
	case "public":
		notes = []string{i18n.T("doctor.public", map[string]any{"host": endpoint.ListenHost, "port": endpoint.ListenPort})}
	}
	return notes, errors
}
