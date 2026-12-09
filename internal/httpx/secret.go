package httpx

import (
	"crypto/subtle"
	"io"
	"net/http"
)

// SecretEqual compares two secrets in constant time, so the comparison itself
// does not tell an attacker how much of a guess was right.
func SecretEqual(got, want string) bool {
	return want != "" && subtle.ConstantTimeCompare([]byte(got), []byte(want)) == 1
}

// ReadBody reads at most max bytes of the request body. Unlike DecodeJSON it
// keeps the bytes, for a body whose shape is not ours to decide (a webhook).
func ReadBody(r *http.Request, max int64) ([]byte, error) {
	return io.ReadAll(io.LimitReader(r.Body, max))
}
