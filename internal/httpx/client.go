package httpx

import (
	"context"
	"crypto/subtle"
	"net"
	"net/http"
	"net/netip"
)

// Headers the frontend's server sends on every call to this API (browsers
// never call it directly).
const (
	// HeaderInternalToken carries the secret shared by the frontend and this API.
	HeaderInternalToken = "X-Internal-Token"
	// HeaderClientIP carries the visitor's address as the frontend saw it. It
	// is only believed on a request that carries the internal token.
	HeaderClientIP = "X-Client-IP"
)

// MsgForbidden is shown when a request does not come from the frontend.
const MsgForbidden = "Không có quyền truy cập"

type clientKey struct{}

// ClientIP is the address rate limits are counted against: the one set by
// Gate, or else the connection's own address. It is "" for a caller Gate
// could not tell apart from the frontend's server (see Gate).
func ClientIP(r *http.Request) string {
	if ip, ok := r.Context().Value(clientKey{}).(string); ok {
		return ip
	}
	return remoteIP(r)
}

func remoteIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

// Gate decides who may call the API and who the visitor is.
//
// With a token, every request except the paths in open (the health check)
// must carry it in HeaderInternalToken, or it is refused with 403: only the
// frontend's server knows it. Such a request may name the visitor's address
// in HeaderClientIP; one that names nobody is the frontend's own (a cached
// read, prerendering at build time): the client is unknown ("") and is not
// rate limited per request. Without a token every request is let through and the
// visitor is the connection's address; client headers are never believed,
// since anyone could send them. A call from this machine (loopback) is then
// the frontend's server speaking for all its visitors: the client is unknown
// (""), and is not rate limited per request.
func Gate(token string, open ...string) Middleware {
	skip := make(map[string]bool, len(open))
	for _, p := range open {
		skip[p] = true
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ip := remoteIP(r)
			if token == "" {
				if addr, err := netip.ParseAddr(ip); err == nil && addr.Unmap().IsLoopback() {
					ip = ""
				}
			} else if !skip[r.URL.Path] {
				got := r.Header.Get(HeaderInternalToken)
				if subtle.ConstantTimeCompare([]byte(got), []byte(token)) != 1 {
					Error(w, http.StatusForbidden, MsgForbidden)
					return
				}
				ip = ""
				if addr, err := netip.ParseAddr(r.Header.Get(HeaderClientIP)); err == nil {
					ip = addr.Unmap().String()
				}
			}
			next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), clientKey{}, ip)))
		})
	}
}

// SecureHeaders sets the headers that keep a browser from doing anything
// with an API answer but read it: no sniffing, no framing, no scripts, no
// referrer.
func SecureHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Content-Security-Policy", "default-src 'none'; frame-ancestors 'none'")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Cross-Origin-Resource-Policy", "same-site")
		next.ServeHTTP(w, r)
	})
}
