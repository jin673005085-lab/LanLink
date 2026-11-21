package transport

import "strings"

// NormalizeSignalURL accepts a bare domain from the desktop settings form.
func NormalizeSignalURL(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if !strings.Contains(raw, "://") {
		raw = "https://" + raw
	}
	u, err := signalBase(raw)
	if err != nil {
		return "", err
	}
	return u.String(), nil
}
