package doctor

import (
	"os/exec"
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
		if endpoint.PublicBaseURL != "" && !strings.Contains(endpoint.PublicBaseURL, "trycloudflare.com") {
			return []string{i18n.T("doctor.named_host", nil)}, nil
		}
		notes = []string{i18n.T("doctor.trycloudflare", nil)}
		if _, err := exec.LookPath("cloudflared"); err != nil {
			errors = []string{i18n.T("doctor.missing_cloudflared", map[string]any{"install": i18n.T("install.cloudflared", nil)})}
		}
	case "public":
		notes = []string{i18n.T("doctor.public", map[string]any{"host": endpoint.ListenHost, "port": endpoint.ListenPort})}
	}
	return notes, errors
}
