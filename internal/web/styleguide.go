package web

import (
	"context"
	"io"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/a-h/templ"
)

// styleguide serves GET /styleguide, the page that shows the design system
// (docs/GUIDE.md). Only development has it. Anyone may see it, so that the
// design system can be checked before there's an admin; a signed-in user
// sees it in the shell, with the side navigation.
func (s *server) styleguide(w http.ResponseWriter, r *http.Request, v *viewer) {
	s.render(w, r, http.StatusOK, styleguidePage(s.newPage(r, v, "Styleguide"), time.Now()))
}

// sampleRelativeTime is a relative time of the styleguide: a time, and
// what it is.
type sampleRelativeTime struct {
	label string
	at    time.Time
}

// sampleRelativeTimes are the styleguide's relative times, from now, in
// the past and in the future.
func sampleRelativeTimes(now time.Time) []sampleRelativeTime {
	return []sampleRelativeTime{
		{"Now", now},
		{"5 seconds ago", now.Add(-5 * time.Second)},
		{"3 minutes ago", now.Add(-3 * time.Minute)},
		{"2 hours ago", now.Add(-2 * time.Hour)},
		{"Yesterday", now.Add(-26 * time.Hour)},
		{"In 10 minutes", now.Add(10 * time.Minute)},
	}
}

// sampleSchedule is the styleguide's schedule's next times (UI-52): 02:30
// every day in Europe/Sarajevo, around the night in March 2027 when the
// clocks go forward from 02:00 to 03:00, whose 02:30 comes once, at 03:00.
func sampleSchedule() schedulePreview {
	times := []time.Time{
		time.Date(2027, time.March, 26, 1, 30, 0, 0, time.UTC),
		time.Date(2027, time.March, 27, 1, 30, 0, 0, time.UTC),
		time.Date(2027, time.March, 28, 1, 0, 0, 0, time.UTC),
		time.Date(2027, time.March, 29, 0, 30, 0, 0, time.UTC),
		time.Date(2027, time.March, 30, 0, 30, 0, 0, time.UTC),
	}
	return schedulePreview{zone: "Europe/Sarajevo", times: newScheduleTimes(times, "Europe/Sarajevo")}
}

// sampleTimeZoneField is the styleguide's text field with a list of
// suggestions, as a job's time zone (UI-52).
func sampleTimeZoneField() formField {
	return formField{id: "sample-time-zone", name: "time_zone", label: "Time zone", kind: "text", value: "Europe/Sarajevo",
		autocomplete: "off", verbatim: true, list: "sample-time-zones",
		hint: "An IANA time zone, such as Europe/Sarajevo: type to search them."}
}

// swatch is a color token of the styleguide: its name, and the class that
// fills a swatch with it. Classes are written out in full, so that a search
// for one finds its uses.
type swatch struct {
	name, class string
	// outlined draws a border around the swatch, for the colors of
	// surfaces, which the page's background would hide.
	outlined bool
}

// swatches are the color tokens, in the order of app.css.
var swatches = []swatch{
	{"page", "bg-page", true},
	{"surface", "bg-surface", true},
	{"field", "bg-field", true},
	{"hover", "bg-hover", true},
	{"line", "bg-line", false},
	{"line-strong", "bg-line-strong", false},
	{"fg", "bg-fg", false},
	{"muted", "bg-muted", false},
	{"accent", "bg-accent", false},
	{"button", "bg-button", false},
	{"button-secondary", "bg-button-secondary", false},
	{"danger", "bg-danger", false},
	{"warning", "bg-warning", false},
	{"success", "bg-success", false},
	{"info", "bg-info", false},
}

// typeSample shows a type token: its classes, and what it's for.
type typeSample struct {
	class, use string
}

// typeSamples are the type tokens, from the largest.
var typeSamples = []typeSample{
	{"text-heading-04", "Page titles"},
	{"text-heading-03", "Section titles"},
	{"text-heading-compact-01", "Table headers and notice titles"},
	{"text-body-01", "Running text, the page's default"},
	{"text-body-compact-01", "Fields, buttons, tables and notices"},
	{"text-label-01", "Labels, helper text and tags"},
	{"font-mono text-code-02", "Timestamps and IDs in tables: 2026-12-11 14:02"},
	{"font-mono text-code-01", "Tokens and IDs in small print: mli_7Hq2…"},
}

// sampleFailure is the notice of a call to the API that failed, with the
// ID of its request.
var sampleFailure = alert{
	kind:      noticeError,
	title:     "Something went wrong.",
	message:   "Try again, and if it keeps failing, look up the request ID in the master's log.",
	requestID: "01938f2a-6b1c-7d3e-9f40-5a6b7c8d9e0f",
}

// sampleSwitcher is the styleguide's project switcher, in genomics, with
// another project whose name wraps.
var sampleSwitcher = switcher{
	current: apiProject{ID: "sample-genomics", Name: "genomics"},
	others: []apiProject{
		{ID: "sample-proteomics", Name: "proteomics"},
		{ID: "sample-cohort", Name: "Single-cell sequencing of the 2026 cohort"},
	},
}

// sampleEmail is the text field of the styleguide's first form, with an
// error.
var sampleEmail = formField{
	id: "email", name: "email", label: "Email", kind: "email", value: "alan@example.com",
	err: "A user with this email already exists.",
}

// sampleName and sampleDescription are the fields of the styleguide's
// second form, a text field and a textarea, with their hints.
var (
	sampleName = formField{
		id: "name", name: "name", label: "Name", kind: "text", value: "genomics",
		autocomplete: "off", hint: "Up to 100 characters.", required: true,
	}
	sampleDescription = formField{
		id: "description", name: "description", label: "Description",
		value: "Sequencing pipelines.\nOne manager and two workers.",
		hint:  "Optional. Up to 10,000 characters.",
	}
)

// sampleRoleForm is the scope and the permissions of the styleguide's third
// form, Create role's: a switch of links, and checkboxes, checked and not,
// one of them a sensitive permission's, with its small tag.
var sampleRoleForm = newRoleForm(newRolePath(scopeProject), scopeProject, "", "", []apiPermission{
	{Name: "project.read", Scope: scopeProject, Description: "See the project. Every project role includes it."},
	{Name: "project.delete", Scope: scopeProject, Description: "Delete the project.", Sensitive: true},
	{Name: "servers.read", Scope: scopeProject, Description: "List and read servers, and ping them."},
	{Name: "servers.create", Scope: scopeProject, Description: "Create servers."},
}, []string{"project.read", "servers.read"})

// sampleSourceLinks and samplePrivateKey are the styleguide's fourth form,
// Add SSH key's, to paste a key: a switch of links, labeled with formSwitch,
// and a textarea for code, which is monospace, and isn't spellchecked.
var (
	sampleSourceLinks = []switchLink{
		{label: "Generate", href: "/styleguide"},
		{label: "Paste", href: "/styleguide", current: true},
	}
	samplePrivateKey = formField{
		id: "sample-private-key", name: "private_key", label: "Private key", autocomplete: "off", required: true,
		rows: 8, code: true, hint: "Paste the private key again: no page shows one, not even the one that you just pasted.",
	}
)

// sampleCluster is the styleguide's radio group, Create project's cluster
// type, with Kubernetes checked, and sampleClusterError the same with an
// error and none checked.
var (
	sampleCluster      = sampleClusterChoice(clusterKubernetes, "")
	sampleClusterError = sampleClusterChoice("", "Choose the project's cluster.")
)

// sampleClusterChoice returns Create project's radio group of the cluster
// type, with its own ids, value checked, and err.
func sampleClusterChoice(value, err string) radioField {
	f := newProjectForm("", "").withCluster(clusterSwarm).cluster
	f.id, f.value, f.err = "sample-cluster", value, err
	if err != "" {
		f.id = "sample-cluster-error"
	}
	return f
}

// sampleAddress, samplePort and sampleKeyChoice are the styleguide's fifth
// form, step 1 of Add server's, in a busy form: inputs for values that
// machines read as they're typed, the port's with a numeric keyboard, and
// a select with an error, as when the chosen SSH key is gone.
var (
	sampleAddress = formField{
		id: "sample-address", name: "address", label: "Address", kind: "text", value: "10.213.0.11",
		autocomplete: "off", verbatim: true, required: true,
		hint: "An IP address, or a DNS name that the master can resolve, without a scheme or a port.",
	}
	samplePort = formField{
		id: "sample-port", name: "port", label: "Port", kind: "text", value: "22",
		autocomplete: "off", verbatim: true, inputMode: "numeric",
		hint: "The server's SSH port: 22, unless its SSH listens on another one.",
	}
	sampleKeyChoice = selectField{
		id: "sample-ssh-key", name: "ssh_key_id", label: "SSH key", value: "sample-gone",
		options: []selectOption{{value: "sample-deploy", label: "deploy"}, {value: "sample-backup", label: "backup"}},
		hint:    "The project's SSH key that the master signs in with.",
		err:     "Choose one of the project's SSH keys.",
	}
)

// sampleRoot and sampleRootDisabled are the styleguide's checkboxes, as
// the server commands' Run as root is (UI-39): one that the user checks,
// and one that a project's setting disables.
var (
	sampleRoot = checkField{id: "sample-root", name: "root", value: "true", checked: true,
		hint: "Through sudo -n when the SSH user isn't root."}
	sampleRootDisabled = checkField{id: "sample-root-disabled", name: "root", value: "true", disabled: true,
		hint: "The project's settings allow commands only as each server's SSH user."}
)

// samplePublicKey is the value of the styleguide's copy button.
const samplePublicKey = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIOMqqnkVzrm0SdG6UOoqKLsabgH5C9okWi0dh2l9GKJl mylab:sample"

// sampleInvite is a row of the styleguide's table of invites.
type sampleInvite struct {
	email string
	roles []string
	// status and label are the invite's state.
	status status
	label  string
	// expires is when a pending or expired invite expires, or the zero
	// time.
	expires        time.Time
	resend, revoke bool
}

// rowName is what screen readers read after the labels of the row's
// buttons, which tells the rows' buttons apart (docs/GUIDE.md).
func (inv sampleInvite) rowName() string {
	return " the invite to " + inv.email
}

// sampleInvites show the table's states: one role, two that wrap, none, and
// each status.
var sampleInvites = []sampleInvite{
	{"ada@example.com", []string{"admin"}, statusPending, "Pending", sampleTime(2026, 12, 11, 14, 2), true, true},
	{"grace@example.com", []string{"project-creator", "maintainer in genomics"}, statusPending, "Pending", sampleTime(2026, 12, 10, 9, 15), true, true},
	{"alan@example.com", nil, statusSuccess, "Accepted", time.Time{}, false, false},
	{"edsger@example.com", nil, statusWarning, "Expired", sampleTime(2026, 11, 30, 16, 40), false, false},
	{"linus@example.com", nil, statusInactive, "Revoked", time.Time{}, false, false},
}

// sampleStatusLinks are the styleguide's switch of links, which filters its
// table by status, as the list of invites' does, with All current.
var sampleStatusLinks = []switchLink{
	{label: "All", href: "/styleguide", current: true},
	{label: "Pending", href: "/styleguide"},
	{label: "Accepted", href: "/styleguide"},
	{label: "Expired", href: "/styleguide"},
	{label: "Revoked", href: "/styleguide"},
}

// sampleTime returns a time of the styleguide's samples, in UTC.
func sampleTime(year int, month time.Month, day, hour, minute int) time.Time {
	return time.Date(year, month, day, hour, minute, 0, 0, time.UTC)
}

// gib returns n gibibytes, in bytes.
func gib(n float64) uint64 { return uint64(n * (1 << 30)) }

// sampleVitalsPanel is a vitals panel of the styleguide, and what its
// state is.
type sampleVitalsPanel struct {
	label  string
	vitals vitalsView
}

// sampleHistory returns a sample CPU chart's points, from five minutes ago
// to 10 seconds ago, one every 10 seconds, each percent(i) for the ith
// from the oldest, or a gap where it's negative; a point that's NaN is
// left out, as when a report didn't come.
func sampleHistory(id string, percent func(i int) float64) []cpuPoint {
	var pts []cpuPoint
	for i := range 29 {
		p := percent(i)
		if math.IsNaN(p) {
			continue
		}
		pt := cpuPoint{key: id + "-" + strconv.Itoa(i), ageMS: int64(290-10*i) * 1000}
		if p >= 0 {
			pt.percent = &p
		}
		pts = append(pts, pt)
	}
	return pts
}

// sampleVitals are the styleguide's vitals panels, one for each state: a
// host that's well, whose CPU chart has a gap; one whose memory and storage
// are high or critical, whose report is stale; one whose every collector
// failed; and a worker that's unavailable. Their CPU charts have five
// minutes of points, which a page's chart, in the browser only, starts
// without.
func sampleVitals(now time.Time) []sampleVitalsPanel {
	report := func(age time.Duration) *apiVitals {
		up := int64(3*86400 + 4*3600 + 12*60)
		return &apiVitals{
			ReceivedAt: now.Add(-age), AgeMS: age.Milliseconds(), CollectedAt: now.Add(-age), UptimeSeconds: &up,
			Network:    &apiNetwork{RxBytesPerSec: 1.5 * 1024 * 1024, TxBytesPerSec: 260 * 1024},
			Containers: &apiContainers{Running: 7, Total: 9},
			Errors:     []apiCollectorError{},
		}
	}
	wave := func(i int) float64 { return 30 + 12*math.Sin(float64(i)/2.5) }

	well := report(3 * time.Second)
	well.CPU = &apiCPU{Cores: 4, Percent: 37.4, Load1: 0.52, Load5: 0.31, Load15: 0.2}
	well.Memory = &apiMemory{Total: gib(8), Used: gib(3.1), Available: gib(4.9)}
	well.Swap = &apiSwap{Total: gib(2), Used: gib(0.2)}
	well.Filesystems = []apiFilesystem{
		{Path: "/", Total: gib(64), Used: gib(16), Free: gib(45), Device: "/dev/sda1", Type: "ext4"},
		{Path: "/var/lib/docker", Total: gib(256), Used: gib(40), Free: gib(203), Device: "/dev/sdb", Type: "xfs",
			DockerDataRoot: true},
		{Path: "/srv/media", Total: gib(400), Used: gib(300), Free: gib(80), Device: "/dev/sdc", Type: "ext4"},
	}
	well.MissingVolumes = []apiMissingVolume{}

	high := report(45 * time.Second)
	high.CPU = &apiCPU{Cores: 2, Percent: 88.2, Load1: 3.9, Load5: 2.75, Load15: 1.4}
	high.Memory = &apiMemory{Total: gib(4), Used: gib(3.4), Available: gib(0.6)}
	high.Swap = &apiSwap{Total: gib(1), Used: gib(0.95)}
	high.Filesystems = []apiFilesystem{{Path: "/", Total: gib(32), Used: gib(28), Free: gib(2.4), Device: "/dev/vda1",
		Type: "ext4", DockerDataRoot: true}}
	high.Errors = []apiCollectorError{{Collector: collectorFilesystems, Message: "/srv/media: statfs /srv/media: permission denied"}}
	high.MissingVolumes = []apiMissingVolume{{Name: "media_config", Stack: "media", Device: "/srv/media/config"},
		{Name: "media_cache", Stack: "media", Device: "/srv/media/cache"}}

	failed := report(4 * time.Second)
	failed.UptimeSeconds, failed.Network, failed.Containers = nil, nil, nil
	failed.Errors = []apiCollectorError{
		{Collector: collectorUptime, Message: "open /proc/uptime: permission denied"},
		{Collector: collectorCPU, Message: "open /proc/stat: permission denied"},
		{Collector: collectorNetwork, Message: "open /proc/net/dev: permission denied"},
		{Collector: collectorMemory, Message: "open /proc/meminfo: permission denied"},
		{Collector: collectorSwap, Message: "open /proc/meminfo: permission denied"},
		{Collector: collectorContainers, Message: "docker: the engine doesn't answer"},
		{Collector: collectorFilesystems, Message: "/: permission denied"},
		{Collector: collectorFilesystems, Message: "/var/lib/docker: permission denied"},
	}

	interval := defaultVitalsInterval
	return []sampleVitalsPanel{
		{"Reporting, after a gap", vitalsView{
			id: "sample-vitals-well", interval: interval, report: well,
			history: sampleHistory("well", func(i int) float64 {
				switch i {
				case 12:
					return -1
				case 13, 14:
					return math.NaN()
				}
				return wave(i)
			}),
		}},
		{"High and critical, stale", vitalsView{
			id: "sample-vitals-high", interval: interval, report: high,
			history: sampleHistory("high", func(i int) float64 {
				if i > 24 {
					return math.NaN()
				}
				return 40 + 2*float64(i)
			}),
		}},
		{"Failed collectors", vitalsView{
			id: "sample-vitals-failed", interval: interval, report: failed,
			history: sampleHistory("failed", wave),
		}},
		{"Unavailable", vitalsView{
			id: "sample-vitals-unavailable", interval: interval, reason: workerUnavailable,
			history: sampleHistory("unavailable", func(i int) float64 {
				if i > 20 {
					return math.NaN()
				}
				return wave(i)
			}),
		}},
	}
}

// sampleMarkdown is a document as the API makes them: with headings, a list, a
// table, code, and a link.
const sampleMarkdown = "# Project inventory\n\nWhat the project has, and its state at 2026-12-10T11:07:08Z.\n\n" +
	"## Project\n\n- Name: `genomics`\n- Cluster type: swarm\n- See [myLab's API](https://lab.example.com/api/v1/openapi.json)\n\n" +
	"## Servers\n\n| Name | Address | Cluster role | What | ID |\n| --- | --- | --- | --- | --- |\n" +
	"| `vm-1` | `192.0.2.10` | manager | The server's worker isn't connected: it's stopped, or it can't reach the master. | `01a24bdc-dadd-7792-a69a-f638e5026a7d` |\n" +
	"| `vm-2` | `192.0.2.11` | worker | — | `01a24bdd-1c6d-771c-87f1-f4921b93d80e` |\n\n### Nodes of the servers\n\nNone\n"

// sampleDocument returns the sample document, rendered.
// sampleDocsHTML is a part of a page of the docs, as the API renders it
// (DOC-01): a heading with its link to itself, a link, code, a highlighted
// code block with the place of its copy button, a notice with the place
// of its icon, and a group of tabs, the web UI's and labctl's, whose second
// has a code block.
const sampleDocsHTML = `<h2 id="sample-deploy">Deploy<a href="#sample-deploy" class="doc-anchor" aria-label="Permalink: Deploy">#</a></h2>
<p>Deploying a stack starts a <a href="#sample-deploy">deployment</a>, which runs on a manager. <code>labctl stack deploy</code> follows it:</p>
<div class="doc-code"><pre id="code:1" tabindex="0"><code data-language="yaml"><span class="hl-comment"># stack.yaml</span>
<span class="hl-tag">services</span>:
  <span class="hl-tag">web</span>:
    <span class="hl-tag">image</span>: <span class="hl-string">"traefik/whoami:v1.10"</span>
    <span class="hl-tag">deploy</span>: {<span class="hl-tag">replicas</span>: <span class="hl-number">2</span>}
</code></pre><copy-button for="code:1"></copy-button></div>
<div class="notice notice-warning doc-notice" role="note"><span data-icon="warning--alt--filled" class="text-warning"></span><div><p class="doc-notice-title">Warning</p>
<p>A deploy replaces the services' tasks, one at a time.</p>
</div></div>
<doc-tabs class="doc-tabs"><div role="tablist" class="doc-tablist" aria-label="Deploy" hidden><button type="button" role="tab" id="tab:1:ui:tab" aria-controls="tab:1:ui" data-tab="ui">Web UI</button><button type="button" role="tab" id="tab:1:cli:tab" aria-controls="tab:1:cli" data-tab="cli">labctl</button></div>
<div id="tab:1:ui" class="doc-tab" data-tab="ui"><p class="doc-tab-label">Web UI</p>
<p>On the stack's page, select <strong>Deploy</strong>.</p>
</div>
<div id="tab:1:cli" class="doc-tab" data-tab="cli"><p class="doc-tab-label">labctl</p>
<div class="doc-code"><pre id="code:2" tabindex="0"><code data-language="sh">labctl stacks deploy hello --follow
</code></pre><copy-button for="code:2"></copy-button></div>
</div>
</doc-tabs>
`

// sampleDocs renders sampleDocsHTML as a docs page does.
func sampleDocs() templ.Component {
	return templ.ComponentFunc(func(ctx context.Context, w io.Writer) error {
		h, err := decorateDocs(ctx, sampleDocsHTML)
		if err != nil {
			return err
		}
		_, err = io.WriteString(w, h)
		return err
	})
}

func sampleDocument() string {
	html, err := renderMarkdown([]byte(sampleMarkdown))
	if err != nil {
		return "" // It renders: a test says so.
	}
	return html
}

// sampleCompanyDocs is the styleguide's company docs' left column: a page
// with a page below it, and a folder without one.
func sampleCompanyDocs() companyDocsView {
	page := &apiCompanyDocsPage{Path: "decisions", Title: "Decisions", Headings: []apiDocsHeading{{Level: 2, ID: "why", Text: "Why"}}}
	return companyDocsView{
		tree: &apiCompanyDocs{
			Folder: "docs/", Commit: "3f2a9c1e0b7d4a5b", Title: "Example Co",
			Home: &apiCompanyDocsPage{Title: "Example Co"},
			Items: []apiCompanyDocsItem{
				{Path: "decisions", Title: "Decisions", HasPage: true, Items: []apiCompanyDocsItem{
					{Path: "decisions/forgejo", Title: "Forgejo over SSH", HasPage: true},
				}},
				{Path: "site", Title: "site", Items: []apiCompanyDocsItem{{Path: "site/master", Title: "The master", HasPage: true}}},
			},
		},
		path: "decisions", page: page,
	}
}

// sampleBindingRows are the styleguide's stacked rows.
var sampleBindingRows = func() []projectBindingRow {
	commit := "3f2a9c1e0b7d4a5b"
	return []projectBindingRow{
		{projectRef: "web", binding: apiGitBinding{Path: "projects/web/", Status: "ok", LastCommit: &commit}},
		{projectRef: "genomics-pipeline-with-a-long-name", binding: apiGitBinding{Path: "projects/genomics/", Status: "error"}},
	}
}()

// sampleParamDefs are the styleguide's typed parameters of a built-in
// (RUN-11): a list of objects, with a secret's select, and an object whose
// field shows only for one of its enum's values.
var sampleParamDefs = []apiBuiltinParameter{
	{Name: "databases", Type: "list", Required: true, Description: "The databases.",
		Items: &apiBuiltinParameter{Type: "object", Fields: []apiBuiltinParameter{
			{Name: "name", Type: "string", Required: true, Description: "Its name."},
			{Name: "password", Type: "secret", Required: true, Description: "Its owner's password."},
		}}},
	{Name: "backup", Type: "object", Required: true, Description: "Where the backups go.", Fields: []apiBuiltinParameter{
		{Name: "repo", Type: "enum", Required: true, Values: []string{"s3", "posix", "none"}, Description: "The repository."},
		{Name: "path", Type: "string", Default: "/var/lib/pgbackrest", Description: "The directory: posix's alone.",
			When: &apiBuiltinCondition{Field: "repo", Values: []string{"posix"}}},
	}},
}

// sampleParams are the fields of sampleParamDefs, with a database's row.
var sampleParams = newParamFields(sampleParamDefs, url.Values{
	"param-databases.0.name": {"app"}, "param-databases.0.password": {"APP_PASSWORD"}, "param-backup.repo": {"posix"},
	"param-backup.path": {"/var/lib/pgbackrest"},
}, true, []string{"APP_PASSWORD", "CIPHER"})
