package web

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// streamingEvents returns api, but for GET /events, which serve answers,
// as the API's stream would, for a caller whose session the fake knows: a
// caller without one gets the API's 401.
func streamingEvents(api *fakeAPI, serve func(w http.ResponseWriter, r *http.Request)) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != apiPath+"/events" {
			api.ServeHTTP(w, r)
			return
		}
		api.mu.Lock()
		api.calls = append(api.calls, fakeCall{method: r.Method, path: r.URL.Path, query: r.URL.RawQuery, header: r.Header.Clone()})
		_, ok := api.sessions[strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")]
		api.mu.Unlock()
		if !ok {
			writeUnauthenticated(w)
			return
		}
		serve(w, r)
	})
}

// startFakeStream starts the fake's answer to a stream, as the API's
// writer does: its headers, then the time to wait before reconnecting.
func startFakeStream(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	w.WriteHeader(http.StatusOK)
	writeFrame(w, "retry: 3000\n\n")
}

// writeFrame writes frame, and flushes it. It reports whether it could.
func writeFrame(w http.ResponseWriter, frame string) bool {
	if _, err := io.WriteString(w, frame); err != nil {
		return false
	}
	return http.NewResponseController(w).Flush() == nil
}

// runEvent returns the frame of a playbook_run.updated event with id, of
// the run with runID, in status.
func runEvent(id, runID, status string) string {
	return "id: " + id + "\nevent: playbook_run.updated\ndata: {\"project_id\":\"proj-0001\",\"resource\":{\"id\":\"" +
		runID + "\",\"status\":\"" + status + "\"}}\n\n"
}

// getStream gets target, a live stream, as a browser's EventSource does,
// with header.
func (b *browser) getStream(target string, header map[string]string) *httptest.ResponseRecorder {
	b.t.Helper()
	req := httptest.NewRequestWithContext(b.t.Context(), http.MethodGet, target, nil)
	req.Header.Set("Accept", "text/event-stream")
	for k, v := range header {
		req.Header.Set(k, v)
	}
	return b.do(req)
}

// streamEvents returns the events of rec's stream, each as its fields,
// without the retry and the comments.
func streamEvents(rec *httptest.ResponseRecorder) []string {
	var events []string
	for block := range strings.SplitSeq(rec.Body.String(), "\n\n") {
		if block == "" || strings.HasPrefix(block, "retry:") || strings.HasPrefix(block, ":") {
			continue
		}
		events = append(events, block)
	}
	return events
}

func TestLiveStream(t *testing.T) {
	api := newFakeAPI().withAdmin()
	token := api.signIn(adminEmail)
	h := streamingEvents(api, func(w http.ResponseWriter, _ *http.Request) {
		startFakeStream(w)
		writeFrame(w, ": ping\n\n")
		writeFrame(w, runEvent("e1-1", "run-<script>alert(1)</script>", "running"))
		writeFrame(w, "id: e1-2\nevent: reset\ndata: {\"reason\":\"lagged\"}\n\n")
		writeFrame(w, runEvent("e1-3", "run-2", "succeeded"))
		writeFrame(w, "event: closed\ndata: {\"reason\":\"session_ended\"}\n\n")
	})
	b := newBrowser(t, Config{Development: true}, h, nil)
	b.cookies[sessionCookie] = token

	// The stream has the API's headers, and its events, as the page's,
	// with the API's IDs: each as HTML that templ renders, which escapes
	// what the event holds. A reset passes on, and a closed event, but for
	// a shutdown, ends the stream for good.
	rec := b.getStream(liveDemoStreamPath, map[string]string{"Last-Event-ID": "e1-0", "Origin": "http://localhost:8080"})
	for header, want := range map[string]string{
		"Content-Type": "text/event-stream; charset=utf-8", "Cache-Control": "no-cache", "X-Accel-Buffering": "no",
	} {
		if got := rec.Header().Get(header); got != want {
			t.Errorf("GET the live stream: %s = %q, want %q", header, got, want)
		}
	}
	body := rec.Body.String()
	if rec.Code != http.StatusOK || !strings.HasPrefix(body, "retry: 3000\n\n: ping\n\n") {
		t.Errorf("GET the live stream: %d, starting %.40q; want 200, the retry, then the ping", rec.Code, body)
	}
	events := streamEvents(rec)
	if len(events) != 4 {
		t.Fatalf("GET the live stream: %d events, want 4:\n%s", len(events), body)
	}
	for i, want := range []string{
		"id: e1-1\nevent: event\ndata: <li ",
		"id: e1-2\nevent: reset\ndata: lagged",
		"id: e1-3\nevent: event\ndata: <li ",
		"event: ended\ndata: session_ended",
	} {
		if !strings.HasPrefix(events[i], want) {
			t.Errorf("GET the live stream: event %d is\n%s\nwant it to start\n%s", i, events[i], want)
		}
	}
	if strings.Contains(body, "<script>") || !strings.Contains(events[0], "run-&lt;script&gt;alert(1)&lt;/script&gt;") {
		t.Errorf("GET the live stream: the first event isn't escaped:\n%s", events[0])
	}
	if strings.Contains(body, token) {
		t.Error("GET the live stream: the stream has the session's token")
	}
	for _, line := range strings.Split(events[0], "\n")[2:] {
		if !strings.HasPrefix(line, "data: ") {
			t.Errorf("GET the live stream: the event's line %q isn't data", line)
		}
	}

	// The API got the browser's Last-Event-ID and Origin, with the
	// session's token as a bearer token.
	calls := callsOf(api, http.MethodGet, "/events")
	if len(calls) != 1 {
		t.Fatalf("GET the live stream: %d calls of the API's stream, want 1", len(calls))
	}
	for header, want := range map[string]string{
		"Last-Event-Id": "e1-0", "Origin": "http://localhost:8080", "Authorization": "Bearer " + token, "Accept": "text/event-stream",
	} {
		if got := calls[0].header.Get(header); got != want {
			t.Errorf("GET the live stream: the API got %s = %q, want %q", header, got, want)
		}
	}
}

func TestLiveStreamEnds(t *testing.T) {
	for _, tc := range []struct {
		name string
		// frames are what the API's stream sends, unless status is the
		// API's refusal to open it.
		frames string
		status int
		// signedOut sends the request without a session, and revoked with
		// one that the API no longer knows.
		signedOut, revoked bool
		want               []string
		wantStatus         int
	}{
		{name: "a shutdown", frames: runEvent("e1-1", "run-1", "running") + "event: closed\ndata: {\"reason\":\"shutting_down\"}\n\n",
			want: []string{"id: e1-1\nevent: event\n"}, wantStatus: http.StatusOK},
		{name: "a revoked permission", frames: "event: closed\ndata: {\"reason\":\"permission_revoked\"}\n\n",
			want: []string{"event: ended\ndata: permission_revoked"}, wantStatus: http.StatusOK},
		{name: "a stream that the API ends without closed", frames: runEvent("e1-1", "run-1", "queued"),
			want: []string{"id: e1-1\nevent: event\n"}, wantStatus: http.StatusOK},
		{name: "a browser that isn't signed in", signedOut: true,
			want: []string{"event: ended\ndata: session_ended"}, wantStatus: http.StatusOK},
		{name: "a session that has ended", revoked: true,
			want: []string{"event: ended\ndata: session_ended"}, wantStatus: http.StatusOK},
		{name: "a stream that the API refuses", status: http.StatusForbidden,
			want: []string{"event: ended\ndata: not_allowed"}, wantStatus: http.StatusOK},
		{name: "too many streams", status: http.StatusTooManyRequests, wantStatus: http.StatusTooManyRequests},
		{name: "a stream that fails", status: http.StatusInternalServerError, wantStatus: http.StatusInternalServerError},
	} {
		api := newFakeAPI().withAdmin()
		h := streamingEvents(api, func(w http.ResponseWriter, _ *http.Request) {
			switch tc.status {
			case http.StatusForbidden:
				writePermissionDenied(w, "project.read")
				return
			case http.StatusTooManyRequests:
				w.Header().Set("Retry-After", "7")
				writeProblem(w, tc.status, "stream_limit_reached", "too many open streams")
				return
			case http.StatusInternalServerError:
				writeProblem(w, tc.status, "internal", "internal server error")
				return
			}
			startFakeStream(w)
			writeFrame(w, tc.frames)
		})
		b := newBrowser(t, Config{Development: true}, h, nil)
		if !tc.signedOut {
			b.cookies[sessionCookie] = api.signIn(adminEmail)
		}
		if tc.revoked {
			// The API knows who the user is, but not the stream's
			// session, as after a sign-out in another tab.
			h = streamingEvents(api, func(w http.ResponseWriter, _ *http.Request) { writeUnauthenticated(w) })
			b = newBrowser(t, Config{Development: true}, h, nil)
			b.cookies[sessionCookie] = api.signIn(adminEmail)
		}
		rec := b.getStream(liveDemoStreamPath, nil)
		if rec.Code != tc.wantStatus {
			t.Errorf("%s: status %d, want %d", tc.name, rec.Code, tc.wantStatus)
		}
		events := streamEvents(rec)
		if tc.wantStatus != http.StatusOK {
			if strings.HasPrefix(rec.Header().Get("Content-Type"), "text/event-stream") {
				t.Errorf("%s: a stream, want a plain error, which the browser retries", tc.name)
			}
			if tc.wantStatus == http.StatusTooManyRequests && rec.Header().Get("Retry-After") != "7" {
				t.Errorf("%s: Retry-After %q, want the API's", tc.name, rec.Header().Get("Retry-After"))
			}
			continue
		}
		if len(events) != len(tc.want) {
			t.Errorf("%s: the events %q, want %d", tc.name, events, len(tc.want))
			continue
		}
		for i, want := range tc.want {
			if !strings.HasPrefix(events[i], want) {
				t.Errorf("%s: event %d is %q, want it to start %q", tc.name, i, events[i], want)
			}
		}
		if b.cookies[sessionCookie] == "" && !tc.signedOut {
			t.Errorf("%s: the session's cookie went, want it kept for the sign-in page to say that the session ended", tc.name)
		}
	}
}

// TestLiveStreamDrop checks the styleguide's demonstration, whose stream
// drops the connection after ?drop= events, so that the browser resumes: the
// API's stream ends too, once the UI stops reading it.
func TestLiveStreamDrop(t *testing.T) {
	api := newFakeAPI().withAdmin()
	done := make(chan struct{})
	h := streamingEvents(api, func(w http.ResponseWriter, r *http.Request) {
		defer close(done)
		startFakeStream(w)
		for i := range 100 {
			if !writeFrame(w, runEvent("e1-"+string(rune('a'+i%26)), "run-1", "running")) {
				return
			}
			select {
			case <-r.Context().Done():
				return
			default:
			}
		}
	})
	b := newBrowser(t, Config{Development: true}, h, nil)
	b.cookies[sessionCookie] = api.signIn(adminEmail)
	rec := b.getStream(liveDemoStreamPath+"?drop=2", nil)
	if events := streamEvents(rec); len(events) != 2 {
		t.Errorf("GET the live stream with drop=2: %d events, want 2", len(events))
	}
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Error("GET the live stream with drop=2: the API's stream goes on after the UI stopped reading it")
	}
}

func TestLiveReload(t *testing.T) {
	b := newBrowser(t, Config{}, newFakeAPI().withAdmin(), nil)
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/live/reload", nil)
	req.Header.Set("HX-Request", "true")
	rec := b.do(req)
	if rec.Code != http.StatusNoContent || rec.Header().Get("HX-Refresh") != "true" {
		t.Errorf("GET /live/reload from htmx: %d, HX-Refresh %q; want 204, true", rec.Code, rec.Header().Get("HX-Refresh"))
	}
	checkRedirect(t, "GET /live/reload", b.get("/live/reload"), "/")

	// A request of htmx's whose session has ended goes to sign in, rather
	// than have htmx swap the sign-in page in.
	req = httptest.NewRequestWithContext(t.Context(), http.MethodGet, liveDemoStatePath, nil)
	req.Header.Set("HX-Request", "true")
	dev := newBrowser(t, Config{Development: true}, newFakeAPI().withAdmin(), nil)
	dev.cookies[sessionCookie] = "mls_gone"
	rec = dev.do(req)
	if rec.Code != http.StatusNoContent || rec.Header().Get("HX-Redirect") != "/sign-in" || rec.Header().Get("Location") != "" {
		t.Errorf("GET the live state from htmx, signed out: %d, HX-Redirect %q, Location %q; want 204, /sign-in, none",
			rec.Code, rec.Header().Get("HX-Redirect"), rec.Header().Get("Location"))
	}
}

func TestLiveDemoPage(t *testing.T) {
	api := newFakeAPI().withAdmin()
	b := newBrowser(t, Config{Development: true}, api, nil)
	b.cookies[sessionCookie] = api.signIn(adminEmail)

	// The live page loads htmx, with eval off, and its SSE extension, and
	// its region connects to the page's stream, which drops the
	// connection if the page says so.
	rec := b.get(liveDemoPath + "?drop=3")
	checkPage(t, "GET the live page", rec, http.StatusOK, "Events")
	checkHTML(t, "GET the live page", rec,
		`<meta name="htmx-config" content="{&#34;allowEval&#34;:false,&#34;selfRequestsOnly&#34;:true,`,
		`<script src="`+staticPath("vendor/htmx.min.js")+`" defer></script>`,
		`<script src="`+staticPath("vendor/htmx-ext-sse.min.js")+`" defer></script>`,
		`<div hx-ext="sse" sse-connect="/styleguide/live/events?drop=3" sse-close="ended">`,
		`<div hidden hx-trigger="sse:reset" hx-get="/styleguide/live/state" hx-target="#live-events" hx-swap="outerHTML"></div>`,
		`<div hidden hx-trigger="sse:ended" hx-get="/live/reload" hx-swap="none"></div>`,
		`<ul id="live-events" sse-swap="event" hx-swap="afterbegin" aria-live="polite" class="space-y-2">`,
		`<a href="/styleguide/live?drop=3" class="px-2 sm:px-4" aria-current="page">Drop it every 3 events</a>`,
		`<a href="/styleguide" class="sidenav-link" aria-current="page">`)
	if strings.Contains(rec.Body.String(), api.sessionToken(adminEmail)) {
		t.Error("GET the live page: the page has the session's token")
	}

	// A reset gets the region's list again, which says so.
	checkPage(t, "GET the live state", b.get(liveDemoStatePath), http.StatusOK, "The stream missed events, so the list loaded again")

	// Other pages don't load htmx, and production has no live page.
	if strings.Contains(b.get("/").Body.String(), "htmx") {
		t.Error("GET /: the page loads htmx, want only live pages to")
	}
	prod := newBrowser(t, Config{}, api, nil)
	prod.cookies[sessionCookie] = api.signIn(adminEmail)
	for _, target := range []string{liveDemoPath, liveDemoStreamPath, liveDemoStatePath} {
		checkPage(t, "GET "+target+" in production", prod.get(target), http.StatusNotFound, "Page not found")
	}
}

func TestRelativeTime(t *testing.T) {
	var b strings.Builder
	if err := relativeTime(utcTime(2026, 12, 8, 9, 26).Add(3*time.Second)).Render(t.Context(), &b); err != nil {
		t.Fatal(err)
	}
	want := `<script type="module" src="` + staticPath("relative-time.js") + `"></script><relative-time>` +
		`<time datetime="2026-12-08T09:26:03Z" title="2026-12-08 09:26:03 UTC">2026-12-08 09:26</time></relative-time>`
	if b.String() != want {
		t.Errorf("relativeTime renders\n%s\nwant\n%s", b.String(), want)
	}
}

// sessionToken returns the token of a session of the user with email, or
// "" if they have none.
func (f *fakeAPI) sessionToken(email string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	for token, s := range f.sessions {
		if s.email == email {
			return token
		}
	}
	return ""
}
