package web

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func workerURL(p *fakeProject, w *fakeWorker) string {
	return "/projects/" + p.id + "/workers/" + w.id
}

// withWorkersLab is withRunsLab, with a worker on vm-1 that reported
// vitals 3 seconds ago: 37.4 % of its CPU, and 16 GiB of its 64 GiB
// filesystems.
func withWorkersLab(api *fakeAPI) (*fakeProject, *fakeServer, *fakeWorker) {
	lab, _, _, srv1, _ := withRunsLab(api)
	wk := api.addWorker(lab, srv1, fakeVitals(fakeCreated, 3*time.Second, 37.4, gib(16)))
	return lab, srv1, wk
}

// getHTMX gets target as htmx does.
func (b *browser) getHTMX(target string) *httptest.ResponseRecorder {
	b.t.Helper()
	req := httptest.NewRequestWithContext(b.t.Context(), http.MethodGet, target, nil)
	req.Header.Set("HX-Request", "true")
	return b.do(req)
}

func TestFormatBytes(t *testing.T) {
	for _, tc := range []struct {
		n    float64
		want string
	}{
		{0, "0 B"}, {512, "512 B"}, {1023, "1023 B"}, {1024, "1 KiB"}, {1536, "1.5 KiB"},
		{1023.96 * 1024, "1 MiB"}, {float64(gib(3.1)), "3.1 GiB"}, {float64(gib(8)), "8 GiB"},
		{float64(gib(9.96)), "10 GiB"}, {float64(gib(64)), "64 GiB"}, {float64(gib(1536)), "1.5 TiB"},
	} {
		if got := formatBytes(tc.n); got != tc.want {
			t.Errorf("formatBytes(%v) = %q, want %q", tc.n, got, tc.want)
		}
	}
	if got := formatRate(-5); got != "0 B/s" {
		t.Errorf("formatRate(-5) = %q, want 0 B/s", got)
	}
}

func TestFormatPeriod(t *testing.T) {
	for _, tc := range []struct {
		seconds int64
		want    string
	}{
		{0, "0 seconds"}, {1, "1 second"}, {59, "59 seconds"}, {60, "1 minute"}, {20 * 60, "20 minutes"},
		{3600, "1 hour"}, {3600 + 120, "1 hour, 2 minutes"}, {86400, "1 day"}, {90000, "1 day, 1 hour"},
		{3*86400 + 4*3600 + 59, "3 days, 4 hours"},
	} {
		if got := formatPeriod(tc.seconds); got != tc.want {
			t.Errorf("formatPeriod(%d) = %q, want %q", tc.seconds, got, tc.want)
		}
	}
}

func TestUsage(t *testing.T) {
	for _, tc := range []struct {
		name               string
		u                  usage
		percent            int
		text, fill, status string
	}{
		{"memory", usage{used: gib(3.1), total: gib(8)}, 39, "3.1 GiB of 8 GiB (39 %)", "fill-accent", ""},
		{"memory at 79.4 %", usage{used: 794, total: 1000}, 79, "794 B of 1000 B (79 %)", "fill-accent", ""},
		{"memory at 79.6 %", usage{used: 796, total: 1000}, 80, "796 B of 1000 B (80 %)", "fill-warning", "High"},
		{"memory at 89.6 %", usage{used: 896, total: 1000}, 90, "896 B of 1000 B (90 %)", "fill-danger", "Critical"},
		{"memory that's full", usage{used: 1000, total: 1000}, 100, "1000 B of 1000 B (100 %)", "fill-danger", "Critical"},
		{"swap of none", usage{}, 0, "0 B of 0 B (0 %)", "fill-accent", ""},
		// A filesystem's percent is of what's used and free, as df's: a
		// reserve that's neither doesn't count.
		{"a filesystem", usage{used: gib(16), total: gib(64), free: gib(48), storage: true}, 25,
			"16 GiB of 64 GiB (48 GiB free)", "fill-accent", ""},
		{"a filesystem with a reserve", usage{used: gib(52), total: gib(64), free: gib(9), storage: true}, 85,
			"52 GiB of 64 GiB (9 GiB free)", "fill-warning", "High"},
	} {
		if got := tc.u.percent(); got != tc.percent {
			t.Errorf("%s: percent %d, want %d", tc.name, got, tc.percent)
		}
		if got := tc.u.text(); got != tc.text {
			t.Errorf("%s: text %q, want %q", tc.name, got, tc.text)
		}
		if got := tc.u.fillClass(); got != tc.fill {
			t.Errorf("%s: fill %q, want %q", tc.name, got, tc.fill)
		}
		if got := tc.u.levelLabel(); got != tc.status {
			t.Errorf("%s: level %q, want %q", tc.name, got, tc.status)
		}
		if (tc.u.level() == nil) != (tc.status == "") {
			t.Errorf("%s: level %v, want one only with a label", tc.name, tc.u.level())
		}
	}
}

func TestWorkerPage(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	lab, srv1, wk := withWorkersLab(api)
	page := workerURL(lab, wk)
	id := "vitals-" + wk.id

	// The page shows the worker, connected, with its server, and its
	// vitals, which poll at the reports' interval, keep the CPU chart, and
	// give it the report's point. The page loads htmx.
	rec := signedInAs(t, api, adminEmail).get(page)
	checkPage(t, "GET the worker", rec, http.StatusOK, "vm-1.lab", "Connected", "0.1.0", "linux/amd64",
		"CPU 37 %", "Load (1, 5, 15 min)", "0.50, 0.25, 0.12", "Cores", "Reported",
		"1 day, 1 hour", "1.5 KiB/s in, 512 B/s out", "3 running of 5")
	checkHTML(t, "GET the worker", rec, `<title>vm-1 · Lab · myLab</title>`,
		`<a href="/projects/`+lab.id+`/servers/`+srv1.id+`" class="link">vm-1</a>`,
		`<div id="`+id+`" class="panel space-y-6 p-4" hx-get="`+page+`/vitals" hx-trigger="every 10000ms" hx-swap="outerHTML">`,
		`<cpu-chart id="`+id+`-cpu" hx-preserve="true" interval="10" aria-hidden="true"`,
		`<cpu-point hidden for="`+id+`-cpu" data-key="2026-03-14T09:26:00Z" data-age-ms="3000" data-percent="37.4"></cpu-point>`,
		`<div role="progressbar" aria-labelledby="`+id+`-memory-label" aria-valuenow="39" aria-valuemin="0" aria-valuemax="100" aria-valuetext="3.1 GiB of 8 GiB (39 %)">`,
		`<span id="`+id+`-memory-label">Memory</span>`, `<rect width="39" height="1" class="fill-accent"></rect>`,
		`<span id="`+id+`-fs-1-label" class="font-mono text-code-02 wrap-anywhere">/var/lib/docker</span>`,
		`aria-valuenow="25" aria-valuemin="0" aria-valuemax="100" aria-valuetext="25 % used: 16 GiB of 64 GiB (48 GiB free)"`,
		`vendor/htmx.min.js" defer></script>`, `cpu-chart.js"></script>`)
	body := rec.Body.String()
	switch {
	case strings.Contains(body, id+"-swap"):
		t.Error("GET the worker: a swap bar, want none for a host without swap")
	case strings.Contains(body, "Stale") || strings.Contains(body, "Unavailable"):
		t.Error("GET the worker: stale or unavailable, want neither for a fresh, complete report")
	}

	// The panel, alone, is what htmx polls for: it swaps the panel's
	// outer HTML, so the script before it isn't there, which each poll
	// would add again.
	b := signedInAs(t, api, adminEmail)
	rec = b.getHTMX(page + "/vitals")
	checkPage(t, "GET the vitals", rec, http.StatusOK, "CPU 37 %")
	if body := rec.Body.String(); !strings.HasPrefix(body, `<div id="`+id+`" class="panel`) || !strings.HasSuffix(body, "</div>") {
		t.Errorf("GET the vitals: want the panel alone, which a swap replaces, without the script before it; got %.200s", body)
	}

	// A filesystem turns to warning from 80 %, and danger from 90 %, which
	// its status says too.
	for _, tc := range []struct {
		used         uint64
		percent      string
		fill, status string
	}{
		{gib(52), "81", "fill-warning", "High"},
		{gib(58), "91", "fill-danger", "Critical"},
	} {
		api.setVitals(wk, fakeVitals(fakeCreated, 3*time.Second, 37.4, tc.used))
		rec := b.getHTMX(page + "/vitals")
		checkPage(t, "GET the vitals at "+tc.percent+" %", rec, http.StatusOK, tc.status)
		checkHTML(t, "GET the vitals at "+tc.percent+" %", rec, `aria-valuenow="`+tc.percent+`"`,
			`<rect width="`+tc.percent+`" height="1" class="`+tc.fill+`"></rect>`)
	}

	// A report older than two intervals is stale.
	api.setVitals(wk, fakeVitals(fakeCreated, 21*time.Second, 37.4, gib(16)))
	checkPage(t, "GET stale vitals", b.getHTMX(page+"/vitals"), http.StatusOK, "Stale",
		"No report for over 20 seconds: these vitals may be out of date.")
	api.setVitals(wk, fakeVitals(fakeCreated, 19*time.Second, 37.4, gib(16)))
	if strings.Contains(b.getHTMX(page+"/vitals").Body.String(), "Stale") {
		t.Error("GET vitals of 19 seconds: stale, want them fresh within two intervals of 10 seconds")
	}

	// The interval is the master's: polls and staleness follow it.
	fast := newBrowser(t, Config{VitalsInterval: 2 * time.Second}, api, nil)
	fast.cookies[sessionCookie] = api.signIn(adminEmail)
	rec = fast.get(page)
	checkPage(t, "GET the worker, every 2 seconds", rec, http.StatusOK, "Stale", "No report for over 4 seconds")
	checkHTML(t, "GET the worker, every 2 seconds", rec, `hx-trigger="every 2000ms"`, `interval="2"`)
}

// The worker's page lists its host's network interfaces (WRK-07), as the
// Cluster page's node cards do: host ones first, each address copyable,
// Docker's bridges and loopback under N more. An older worker's vitals,
// without interfaces, list none; a failed collector says why.
func TestWorkerVitalsInterfaces(t *testing.T) {
	api := newFakeAPI().withAdmin()
	lab, _, wk := withWorkersLab(api)
	v := fakeVitals(fakeCreated, 3*time.Second, 37.4, gib(16))
	v["interfaces"], v["interfaces_omitted"] = fakeInterfaces(), 2
	api.setVitals(wk, v)
	b := signedInAs(t, api, adminEmail)
	id := "vitals-" + wk.id
	rec := b.get(workerURL(lab, wk))
	checkPage(t, "GET the worker", rec, http.StatusOK, "Network interfaces", "3 more: Docker's bridges, loopback and interfaces that are down without addresses",
		"2 more interfaces were left out of the report.")
	checkHTML(t, "GET the worker", rec, `<script type="module" src="`+staticPath("copy-button.js")+`"></script>`,
		`<span class="font-mono">eth0</span>`,
		`<span id="`+id+`-if-0-1" class="font-mono text-code-02 break-all">fe80::42:aff:fed5:b/64</span>`,
		`<copy-button for="`+id+`-if-0-1"`, `<span class="font-mono">lo</span>`)
	if body := b.getHTMX(workerURL(lab, wk) + "/vitals").Body.String(); !strings.Contains(body, "Network interfaces") ||
		strings.Contains(body, "copy-button.js") {
		t.Errorf("the vitals' poll: %.300s", body)
	}

	api.setVitals(wk, fakeVitals(fakeCreated, 3*time.Second, 37.4, gib(16)))
	if body := b.get(workerURL(lab, wk)).Body.String(); strings.Contains(body, "Network interfaces") {
		t.Error("GET an older worker: network interfaces, want none")
	}
	v = fakeVitals(fakeCreated, 3*time.Second, 37.4, gib(16))
	v["errors"] = []map[string]any{{"collector": "interfaces", "message": "netlinkrib: permission denied"}}
	api.setVitals(wk, v)
	checkPage(t, "GET a worker whose interfaces failed", b.get(workerURL(lab, wk)), http.StatusOK, "Network interfaces",
		"netlinkrib: permission denied")
}

func TestWorkerVitalsUnavailable(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	lab, _, wk := withWorkersLab(api)
	page := workerURL(lab, wk)
	id := "vitals-" + wk.id
	b := signedInAs(t, api, adminEmail)

	// A collector that failed leaves its field null: it shows Unavailable,
	// with why, never an empty bar, and the CPU's point is a gap.
	v := fakeVitals(fakeCreated, 3*time.Second, 0, gib(16))
	v["cpu"], v["memory"], v["swap"], v["uptime_seconds"], v["containers"] = nil, nil, nil, nil, nil
	v["filesystems"] = []map[string]any{{"path": "/", "total": gib(64), "used": gib(16), "free": gib(48)}}
	v["errors"] = []map[string]any{
		{"collector": "uptime", "message": "open /proc/uptime: permission denied"},
		{"collector": "cpu", "message": "open /proc/stat: permission denied"},
		{"collector": "memory", "message": "open /proc/meminfo: no such file"},
		{"collector": "swap", "message": "open /proc/meminfo: no such file"},
		{"collector": "containers", "message": "docker: the engine doesn't answer"},
		{"collector": "filesystems", "message": "/var/lib/docker: no such file or directory"},
	}
	api.setVitals(wk, v)
	rec := b.getHTMX(page + "/vitals")
	checkPage(t, "GET vitals with failed collectors", rec, http.StatusOK, "Unavailable",
		"open /proc/uptime: permission denied", "open /proc/stat: permission denied", "open /proc/meminfo: no such file",
		"docker: the engine doesn't answer", "Other storage", "/var/lib/docker: no such file or directory")
	checkHTML(t, "GET vitals with failed collectors", rec,
		`<cpu-point hidden for="`+id+`-cpu" data-key="2026-03-14T09:26:00Z" data-age-ms="3000"></cpu-point>`,
		`aria-labelledby="`+id+`-fs-0-label"`)
	body := rec.Body.String()
	if strings.Contains(body, id+"-memory-label") || strings.Contains(body, id+"-swap-label") || strings.Contains(body, "Load (1, 5, 15 min)") {
		t.Error("GET vitals with failed collectors: a memory or swap bar, or load averages, want Unavailable instead")
	}

	// While the worker isn't connected, the API's 503 shows Unavailable,
	// and breaks the CPU chart's line, with a point that's a gap.
	api.setVitals(wk, nil)
	for _, rec := range []*httptest.ResponseRecorder{b.get(page), b.getHTMX(page + "/vitals")} {
		checkPage(t, "GET unavailable vitals", rec, http.StatusOK, "Unavailable", workerUnavailable)
		checkHTML(t, "GET unavailable vitals", rec, `<cpu-point hidden for="`+id+`-cpu" data-age-ms="0"></cpu-point>`,
			`hx-trigger="every 10000ms"`)
		if strings.Contains(rec.Body.String(), `role="progressbar"`) {
			t.Error("GET unavailable vitals: a bar, want none")
		}
	}

	// A revoked worker reports none: its page doesn't poll.
	wk.revoked = fakeCreated.Add(2 * time.Hour)
	rec = b.get(page)
	checkPage(t, "GET a revoked worker", rec, http.StatusOK, "Revoked", "A revoked worker reports no vitals.")
	if body := rec.Body.String(); strings.Contains(body, "hx-trigger") || strings.Contains(body, "htmx.min.js") {
		t.Error("GET a revoked worker: it polls, want no vitals")
	}

	// One whose server was deleted goes by its host's name.
	wk.revoked, wk.server, wk.connected = time.Time{}, nil, false
	rec = b.get(page)
	checkPage(t, "GET a worker without a server", rec, http.StatusOK, "Deleted", "Not connected")
	checkHTML(t, "GET a worker without a server", rec, `<h1 class="text-heading-04 wrap-anywhere">vm-1.lab</h1>`)
}

func TestWorkerPageNotAllowed(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	lab, _, wk := withWorkersLab(api)
	page := workerURL(lab, wk)

	// A member without workers.read gets the 403 page, which says what it
	// takes, without a call of the API.
	m := signedInAs(t, api, memberEmail)
	before := len(callsOf(api, http.MethodGet, vitalsAPIPath(lab.id, wk.id)))
	for _, target := range []string{page, page + "/vitals"} {
		checkPage(t, "GET "+target+", as a member", m.get(target), http.StatusForbidden, workersNotAllowed)
	}
	if len(callsOf(api, http.MethodGet, vitalsAPIPath(lab.id, wk.id))) != before {
		t.Error("GET the worker, as a member: a call of the vitals, want none")
	}

	// One that doesn't exist is the 404 page, which htmx doesn't swap in.
	admin := signedInAs(t, api, adminEmail)
	checkPage(t, "GET a worker that doesn't exist", admin.get(workerURL(lab, &fakeWorker{id: "nope"})), http.StatusNotFound, "Page not found")
	checkPage(t, "GET the vitals of a worker that doesn't exist", admin.getHTMX(workerURL(lab, &fakeWorker{id: "nope"})+"/vitals"),
		http.StatusNotFound, "Page not found")

	// A poll whose session has ended goes to sign in, rather than swap the
	// sign-in page into the panel.
	gone := newBrowser(t, Config{}, api, nil)
	gone.cookies[sessionCookie] = "mls_gone"
	rec := gone.getHTMX(page + "/vitals")
	if rec.Code != http.StatusNoContent || rec.Header().Get("HX-Redirect") != "/sign-in" {
		t.Errorf("GET the vitals, signed out: %d, HX-Redirect %q; want 204, /sign-in", rec.Code, rec.Header().Get("HX-Redirect"))
	}
}

func TestStyleguideVitals(t *testing.T) {
	// The styleguide shows each state of the vitals: normal, warning,
	// danger, unavailable and stale, with CPU charts that have points, and
	// a gap, but don't poll.
	rec := serve(newHandler(Config{Development: true}),
		httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/styleguide", nil))
	checkPage(t, "GET /styleguide", rec, http.StatusOK, "Host vitals", "CPU 37 %", "3.1 GiB of 8 GiB (39 %)",
		"High", "Critical", "Stale", "Unavailable", workerUnavailable, "open /proc/stat: permission denied")
	checkHTML(t, "GET /styleguide", rec, `class="fill-accent"`, `class="fill-warning"`, `class="fill-danger"`,
		`<cpu-point hidden for="sample-vitals-well-cpu" data-key="well-0" data-age-ms="290000" data-percent="30"></cpu-point>`,
		`<cpu-point hidden for="sample-vitals-well-cpu" data-key="well-12" data-age-ms="170000"></cpu-point>`)
	if strings.Contains(rec.Body.String(), "hx-trigger") {
		t.Error("GET /styleguide: a vitals panel polls, want none")
	}
}

// A newer worker's filesystems (#204): each disk under /mnt, /media or
// /srv has a bar, with its device and type under it, and the one that
// holds Docker's data root says so; the missing volumes are listed, each
// with its stack and its directory.
func TestWorkerVitalsDisks(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	lab, _, wk := withWorkersLab(api)
	page := workerURL(lab, wk)
	id := "vitals-" + wk.id
	b := signedInAs(t, api, adminEmail)

	v := fakeVitals(fakeCreated, 3*time.Second, 37.4, gib(16))
	v["filesystems"] = []map[string]any{
		{"path": "/", "total": gib(64), "used": gib(16), "free": gib(48), "device": "/dev/sda1", "type": "ext4",
			"docker_data_root": true},
		{"path": "/srv/media-cluster", "total": gib(400), "used": gib(300), "free": gib(100), "device": "/dev/sdb",
			"type": "ext4", "docker_data_root": false},
	}
	v["missing_volumes"] = []map[string]any{}
	api.setVitals(wk, v)
	rec := b.getHTMX(page + "/vitals")
	checkPage(t, "GET a newer worker's vitals", rec, http.StatusOK, "/dev/sda1 · ext4 · Docker's data root",
		"/dev/sdb · ext4", "300 GiB of 400 GiB (100 GiB free)")
	checkHTML(t, "GET a newer worker's vitals", rec,
		`<span id="`+id+`-fs-1-label" class="font-mono text-code-02 wrap-anywhere">/srv/media-cluster</span>`)
	if strings.Contains(rec.Body.String(), "Missing volumes") {
		t.Error("GET a newer worker's vitals: Missing volumes, want none without any")
	}

	v["filesystems"] = v["filesystems"].([]map[string]any)[:1]
	v["missing_volumes"] = []map[string]any{{"name": "media_config", "stack": "media", "device": "/srv/media-cluster/config"}}
	api.setVitals(wk, v)
	rec = b.getHTMX(page + "/vitals")
	checkPage(t, "GET vitals with a missing volume", rec, http.StatusOK, "Missing volumes", "Missing",
		"media_config", " of the stack media: ", "/srv/media-cluster/config", " doesn't exist")
}

// The Cluster page's storage counts every filesystem of a newer worker,
// which lists each device once (#216); from an older one, which may list
// one disk twice, as the root's and Docker's data root's, the data root's
// alone, the second, or the root's of a host without Docker, unless the
// other one failed.
func TestCountedFilesystems(t *testing.T) {
	fs := func(path, typ string, dataRoot bool) apiFilesystem {
		return apiFilesystem{Path: path, Type: typ, DockerDataRoot: dataRoot}
	}
	failed := []apiCollectorError{{Collector: collectorFilesystems, Message: "/var/lib/docker: permission denied"}}
	for name, tc := range map[string]struct {
		v    apiVitals
		want string
	}{
		"newer, the data root on the root": {apiVitals{Filesystems: []apiFilesystem{fs("/", "ext4", true),
			fs("/srv/a", "ext4", false)}}, "/ /srv/a"},
		"newer, the data root on a disk": {apiVitals{Filesystems: []apiFilesystem{fs("/", "ext4", false),
			fs("/var/lib/docker", "xfs", true), fs("/srv/a", "ext4", false)}}, "/ /var/lib/docker /srv/a"},
		"newer, without Docker": {apiVitals{Filesystems: []apiFilesystem{fs("/", "ext4", false),
			fs("/srv/a", "ext4", false)}}, "/ /srv/a"},
		"newer, the root failed": {apiVitals{Filesystems: []apiFilesystem{fs("/srv/a", "ext4", false)}}, "/srv/a"},
		"older, with Docker": {apiVitals{Filesystems: []apiFilesystem{fs("/", "", false),
			fs("/var/lib/docker", "", false)}}, "/var/lib/docker"},
		"older, without Docker": {apiVitals{Filesystems: []apiFilesystem{fs("/", "", false)}}, "/"},
		"older, one failed":     {apiVitals{Filesystems: []apiFilesystem{fs("/", "", false)}, Errors: failed}, ""},
		"none":                  {apiVitals{}, ""},
	} {
		var got []string
		for _, f := range countedFilesystems(tc.v) {
			got = append(got, f.Path)
		}
		if strings.Join(got, " ") != tc.want {
			t.Errorf("%s: countedFilesystems = %q, want %q", name, got, tc.want)
		}
	}
}

// A node card's bars (#216): CPU and memory, then a bar for each
// filesystem, labelled with its path, with its device and type, and the
// data root marked, as the worker's page has them; one that failed while
// others didn't is Other storage; none at all, Storage, unavailable.
func TestVitalBars(t *testing.T) {
	v := apiVitals{CPU: &apiCPU{Cores: 4, Percent: 25}, Memory: &apiMemory{Total: gib(8), Used: gib(2)},
		Filesystems: []apiFilesystem{
			{Path: "/", Total: gib(64), Used: gib(16), Free: gib(48), Device: "/dev/sda1", Type: "ext4", DockerDataRoot: true},
			{Path: "/srv/e2e-data", Total: gib(400), Used: gib(340), Free: gib(60), Device: "/dev/loop0", Type: "ext4"},
		}}
	label := func(bars []usage) string {
		var l []string
		for _, b := range bars {
			l = append(l, b.label)
		}
		return strings.Join(l, ", ")
	}
	bars := vitalBars("node-1", v)
	if got := label(bars); got != "CPU, Memory, /, /srv/e2e-data" {
		t.Fatalf("the bars are %s", got)
	}
	if b := bars[2]; b.id != "node-1-fs-0" || !b.path || b.detail != "/dev/sda1 · ext4 · Docker's data root" ||
		b.text() != "16 GiB of 64 GiB (48 GiB free)" {
		t.Errorf("the root's bar: %+v", b)
	}
	if b := bars[3]; b.detail != "/dev/loop0 · ext4" || b.percent() != 85 || b.levelLabel() != "High" {
		t.Errorf("the data disk's bar: %+v", b)
	}

	v.Errors = []apiCollectorError{{Collector: collectorFilesystems, Message: "/srv/b: permission denied"}}
	if bars := vitalBars("node-1", v); label(bars) != "CPU, Memory, /, /srv/e2e-data, Other storage" ||
		bars[4].unavailable != "/srv/b: permission denied" || bars[4].path {
		t.Errorf("with a filesystem that failed: %+v", bars)
	}
	v.Filesystems = nil
	if bars := vitalBars("node-1", v); label(bars) != "CPU, Memory, Storage" || bars[2].unavailable != "/srv/b: permission denied" {
		t.Errorf("with none: %+v", bars)
	}
}
