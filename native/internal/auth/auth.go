package auth

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/luckfu/gemini-hands/native/internal/config"
)

// EnsureOwnerToken returns the owner password, creating auth.json when needed.
func EnsureOwnerToken() (string, bool, error) {
	path := filepath.Join(config.Dir(), "auth.json")
	if data, err := os.ReadFile(path); err == nil {
		var raw map[string]any
		if json.Unmarshal(data, &raw) != nil {
			return "", false, &config.Error{Msg: "Auth file is not valid JSON: " + path}
		}
		token := strings.TrimSpace(stringField(raw["ownerToken"]))
		if len(token) >= 16 {
			return token, false, nil
		}
	} else if !os.IsNotExist(err) {
		return "", false, err
	}
	token := tokenURL(24)
	if err := os.MkdirAll(config.Dir(), 0o700); err != nil {
		return "", false, err
	}
	body, _ := json.MarshalIndent(map[string]string{"ownerToken": token}, "", "  ")
	body = append(body, '\n')
	temp := path + ".tmp"
	if err := os.WriteFile(temp, body, 0o600); err != nil {
		return "", false, err
	}
	if err := os.Rename(temp, path); err != nil {
		_ = os.Remove(temp)
		return "", false, err
	}
	return token, true, nil
}

// LoadOwnerToken returns the current owner password.
func LoadOwnerToken() (string, error) {
	token, _, err := EnsureOwnerToken()
	return token, err
}

// Match compares two secrets without leaking the password through a short-circuit.
func Match(provided, expected string) bool {
	left := sha256.Sum256([]byte(provided))
	right := sha256.Sum256([]byte(expected))
	return hmac.Equal(left[:], right[:])
}

// CopyToClipboard copies text with the first available desktop tool.
func CopyToClipboard(text string) bool {
	candidates := [][]string{{"pbcopy"}, {"wl-copy"}, {"xclip", "-selection", "clipboard"}, {"clip"}}
	for _, argv := range candidates {
		if _, err := exec.LookPath(argv[0]); err != nil {
			continue
		}
		cmd := exec.Command(argv[0], argv[1:]...)
		cmd.Stdin = strings.NewReader(text)
		done := make(chan error, 1)
		go func() { done <- cmd.Run() }()
		select {
		case err := <-done:
			if err == nil {
				return true
			}
		case <-time.After(2 * time.Second):
			_ = cmd.Process.Kill()
		}
	}
	return false
}

func stringField(v any) string {
	s, _ := v.(string)
	return s
}

func tokenURL(n int) string {
	buf := make([]byte, n)
	if _, err := rand.Read(buf); err != nil {
		for i := range buf {
			buf[i] = byte(time.Now().UnixNano() >> uint(i%8))
		}
	}
	return base64.RawURLEncoding.EncodeToString(buf)
}
