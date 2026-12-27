package fab

import (
	"encoding/base64"
	"errors"
	"net"
	"net/http"
	"net/url"

	qrcode "github.com/skip2/go-qrcode"
)

// PhoneQR wraps the main loopback listener, where the owner scans from the
// laptop. Only the configured Serve URL goes into the locally generated image.
func PhoneQR(next http.Handler, host string) (http.Handler, error) {
	u, err := url.Parse("https://" + host + "/")
	if err != nil || u.Host != host || u.Hostname() == "" || u.User != nil || u.Path != "/" || u.RawQuery != "" || u.Fragment != "" {
		return nil, errors.New("Tailscale Serve requires a host with an optional port")
	}
	png, err := qrcode.Encode(u.String(), qrcode.Medium, 216)
	if err != nil {
		return nil, err
	}
	payload := map[string]string{"url": u.String(), "qr": "data:image/png;base64," + base64.StdEncoding.EncodeToString(png)}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/v1/phone" {
			ip, _, err := net.SplitHostPort(r.RemoteAddr)
			if err == nil && net.ParseIP(ip).IsLoopback() {
				w.Header().Set("Cache-Control", "no-store")
				writeJSON(w, http.StatusOK, payload)
				return
			}
		}
		next.ServeHTTP(w, r)
	}), nil
}
