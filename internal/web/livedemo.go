package web

import (
	"encoding/json"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/a-h/templ"
)

// The styleguide's live page (docs/GUIDE.md), in development only: a live
// region that shows the events of the viewer's projects as they come, from
// GET /events, which the UI proxies. Its paths: the page, its stream, and
// its region's state, which a reset gets.
const (
	liveDemoPath       = "/styleguide/live"
	liveDemoStreamPath = liveDemoPath + "/events"
	liveDemoStatePath  = liveDemoPath + "/state"
	// liveDemoEventName is the name of the page's events, which its list
	// swaps in.
	liveDemoEventName = "event"
	// liveDemoListID is the id of the region's list, which a reset
	// replaces.
	liveDemoListID = "live-events"
	// maxDrop is the most events after which the demonstration may drop
	// the connection.
	maxDrop = 100
)

// liveDemoView is the styleguide's live page: the path of its stream, and
// whether it drops the connection.
type liveDemoView struct {
	stream string
	drop   int
	loaded time.Time
}

// switchLinks are the page's links that choose whether the stream drops
// the connection every few events, so that the browser reconnects and
// resumes.
func (v liveDemoView) switchLinks() []switchLink {
	return []switchLink{
		{label: "Keep the connection", href: liveDemoPath, current: v.drop == 0},
		{label: "Drop it every 3 events", href: liveDemoPath + "?drop=3", current: v.drop == 3},
	}
}

// demoEvent is an event of the viewer's projects, as the live page lists
// it: its ID, its type, its project, and the resource that changed, with
// its status, if it has one, and when the page got it.
type demoEvent struct {
	id, name, projectID, resourceID, status string
	at                                      time.Time
}

// dropOf returns the number of events after which the demonstration's
// stream drops the connection, from r's query, or 0 for never.
func dropOf(r *http.Request) int {
	n, err := strconv.Atoi(r.URL.Query().Get("drop"))
	if err != nil || n < 1 || n > maxDrop {
		return 0
	}
	return n
}

// renderDemoEvent returns the live page's event for the API's event e: an
// item of its list, whose text templ escapes, whatever the event holds.
func renderDemoEvent(e apiEvent) (string, templ.Component, bool) {
	var d struct {
		ProjectID string `json:"project_id"`
		Resource  struct {
			ID     string `json:"id"`
			Status string `json:"status"`
		} `json:"resource"`
	}
	_ = json.Unmarshal(e.data, &d)
	de := demoEvent{
		id: e.id, name: e.name, projectID: d.ProjectID, resourceID: d.Resource.ID, status: d.Resource.Status,
		at: time.Now(),
	}
	return liveDemoEventName, liveDemoEvent(de), true
}

// liveDemo serves GET /styleguide/live: the live page, whose stream drops
// the connection every ?drop= events, if it says so.
func (s *server) liveDemo(w http.ResponseWriter, r *http.Request, v *viewer) {
	view := liveDemoView{stream: liveDemoStreamPath, drop: dropOf(r), loaded: time.Now()}
	if view.drop > 0 {
		view.stream += "?" + url.Values{"drop": {strconv.Itoa(view.drop)}}.Encode()
	}
	p := s.newPage(r, v, "Live region")
	p.live = true
	s.render(w, r, http.StatusOK, liveDemoPage(p, view))
}

// liveDemoEvents serves GET /styleguide/live/events: the live page's
// stream, the events of the viewer's projects.
func (s *server) liveDemoEvents(w http.ResponseWriter, r *http.Request, v *viewer) {
	s.serveLive(w, r, v, liveFeed{path: "/events", render: renderDemoEvent, drop: dropOf(r)})
}

// liveDemoState serves GET /styleguide/live/state, which the live region
// gets after a reset: its list, loaded again, which says so.
func (s *server) liveDemoState(w http.ResponseWriter, r *http.Request, _ *viewer) {
	s.render(w, r, http.StatusOK, liveDemoList(time.Now(), true))
}
