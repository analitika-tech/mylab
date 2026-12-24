package web

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"strings"
)

const (
	// flashCookie carries a flash: the notice that a form's post leaves
	// for the page that its redirect goes to, such as "You're signed out."
	// on the sign-in page. The page shows it and deletes the cookie.
	flashCookie = "flash"
	// flashMaxAge is how long a flash waits for its page, in seconds. The
	// browser follows the redirect at once, so a flash that waits longer
	// lost its page, and mustn't turn up on a later one.
	flashMaxAge = 60
	// maxFlashBytes caps the flash's cookie, under the 4096 bytes that
	// browsers keep of a cookie, name and attributes included.
	maxFlashBytes = 3072
)

// alert is a notice whose text a handler writes: what an action did, or
// why it failed.
type alert struct {
	kind noticeKind
	// title and message are sentences, with full stops. Either may be
	// empty.
	title, message string
	// code is the code of the result that the notice is about, such as a
	// registry's test's auth_failed, for the user to look up or report, or
	// "".
	code string
	// requestID is the ID of the API's request that failed, which its log
	// has, for the user to report, or "".
	requestID string
}

// flashData is an alert in the flash's cookie.
type flashData struct {
	Kind      string `json:"k"`
	Title     string `json:"t,omitempty"`
	Message   string `json:"m,omitempty"`
	Code      string `json:"c,omitempty"`
	RequestID string `json:"r,omitempty"`
}

// setFlash leaves a for the next page that the browser gets, in the
// flash's cookie. The cookie holds a's text and its signature, which only
// this process can make: no other site, nor anyone on the network, can
// make the UI show a notice of theirs. A flash too long for a cookie is
// dropped.
func (s *server) setFlash(w http.ResponseWriter, a alert) {
	b, err := json.Marshal(flashData{Kind: a.kind.name, Title: a.title, Message: a.message, Code: a.code, RequestID: a.requestID})
	if err != nil {
		s.log.Error("can't encode a flash", "error", err.Error())
		return
	}
	data := base64.RawURLEncoding.EncodeToString(b)
	value := data + "." + base64.RawURLEncoding.EncodeToString(s.signFlash(data))
	if len(value) > maxFlashBytes {
		s.log.Error("a flash is too long for its cookie", "bytes", len(value))
		return
	}
	http.SetCookie(w, s.cookie(flashCookie, value, flashMaxAge))
}

// flash returns the flash of r's cookie, or nil if it has none, or one
// that this process didn't sign.
func (s *server) flash(r *http.Request) *alert {
	c, err := r.Cookie(s.cookieName(flashCookie))
	if err != nil {
		return nil
	}
	data, sig, ok := strings.Cut(c.Value, ".")
	if !ok {
		return nil
	}
	mac, err := base64.RawURLEncoding.DecodeString(sig)
	if err != nil || !hmac.Equal(mac, s.signFlash(data)) {
		return nil
	}
	b, err := base64.RawURLEncoding.DecodeString(data)
	if err != nil {
		return nil
	}
	var f flashData
	if err := json.Unmarshal(b, &f); err != nil {
		return nil
	}
	kind, ok := noticeKinds[f.Kind]
	if !ok {
		return nil
	}
	return &alert{kind: kind, title: f.Title, message: f.Message, code: f.Code, requestID: f.RequestID}
}

// signFlash returns the signature of a flash's data: its HMAC-SHA256,
// under the key of this process.
func (s *server) signFlash(data string) []byte {
	mac := hmac.New(sha256.New, s.flashKey)
	_, _ = mac.Write([]byte(data))
	return mac.Sum(nil)
}

// deleteFlash deletes the flash's cookie.
func (s *server) deleteFlash(w http.ResponseWriter) {
	http.SetCookie(w, s.cookie(flashCookie, "", -1))
}
