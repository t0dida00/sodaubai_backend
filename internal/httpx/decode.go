package httpx

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
)

// maxBodyBytes caps JSON request bodies.
const maxBodyBytes = 1 << 20

// MsgBadRequest is shown when a request body cannot be decoded.
const MsgBadRequest = "Dữ liệu gửi lên không hợp lệ"

// DecodeJSON decodes the request body into v, rejecting unknown fields,
// trailing data and bodies over 1 MiB. On failure it writes a 400 and
// returns false.
func DecodeJSON(w http.ResponseWriter, r *http.Request, v any) bool {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBodyBytes))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		Error(w, http.StatusBadRequest, MsgBadRequest)
		return false
	}
	if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		Error(w, http.StatusBadRequest, MsgBadRequest)
		return false
	}
	return true
}
