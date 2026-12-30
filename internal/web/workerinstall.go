package web

import (
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/a-h/templ"
)

// workerInstallKey is the built-in playbook that installs the workers.
const workerInstallKey = "worker-install"

// workerPlatform is a platform that the master has a worker for.
type workerPlatform struct{ os, arch string }

// workerPlatforms are the platforms of the master's workers.
var workerPlatforms = []workerPlatform{{"linux", "amd64"}, {"linux", "arm64"}}

// installWorkersPath returns the path of the project's Install workers, and
// workerDownloadPath that of its download of the worker for os and arch.
func (p apiProject) installWorkersPath() string { return p.workersPath() + "/install" }
func (p apiProject) workerDownloadPath(os, arch string) string {
	return p.workersPath() + "/downloads/" + url.PathEscape(os) + "/" + url.PathEscape(arch)
}

// workerDownloadAPIPath returns the path, in the API, of the worker for os
// and arch.
func workerDownloadAPIPath(os, arch string) string {
	return "/worker/downloads/" + url.PathEscape(os) + "/" + url.PathEscape(arch)
}

// workerChecksum returns the SHA-256 of the master's worker for os and
// arch, in hex.
func (c *apiClient) workerChecksum(os, arch string) (string, error) {
	b, err := c.text(workerDownloadAPIPath(os, arch) + "/sha256")
	if err != nil {
		return "", err
	}
	sum, _, _ := strings.Cut(strings.TrimSpace(string(b)), " ")
	return sum, nil
}

// workerDownload is a download of the worker: its platform, the path that
// downloads it, and its SHA-256.
type workerDownload struct {
	platform     workerPlatform
	path, sha256 string
}

func (d workerDownload) label() string      { return d.platform.os + "/" + d.platform.arch }
func (d workerDownload) checksumID() string { return "sha256-" + d.platform.os + "-" + d.platform.arch }

// registerCommand is the command that registers a server's worker, by
// hand, with a join token that it reads without showing it, and pipes to
// the worker's stdin, never on a command line.
type registerCommand struct {
	// id is the element's ID, which its copy button names, and server the
	// server's name, or "" for the command with a placeholder.
	id, server, text string
}

// serverLabel names what the command registers, for its copy button.
func (c registerCommand) serverLabel() string {
	if c.server == "" {
		return "a server's worker"
	}
	return c.server + "'s worker"
}

// installView is Install workers: the form that starts worker-install, and
// the manual way, its fallback.
type installView struct {
	run startRunView
	// downloads are the master's workers, or none, with unavailable
	// saying why, when the master doesn't have them.
	downloads   []workerDownload
	unavailable string
	// registers are the commands that register each server's worker, or
	// one with a placeholder, without servers.read.
	registers  []registerCommand
	tokensPath string
	// hasCluster says that a cluster is formed once the workers are
	// installed.
	hasCluster bool
	// bareMetal says that the workers' access to Docker is optional (P45).
	bareMetal bool
}

// installSteps are the commands that install the worker: without its access
// to Docker in a bare-metal project, which dockerAccessStep gives it.
func (v installView) installSteps() string {
	if v.bareMetal {
		return strings.Replace(installSteps, " --groups docker", "", 1)
	}
	return installSteps
}

// nextStep ends the page's introduction with what follows the workers'
// install, in a project that has a cluster to form.
func (v installView) nextStep() string {
	if v.hasCluster {
		return ": install the workers first, then form the cluster"
	}
	return ""
}

// installSteps are the manual way's commands that install the worker, its
// user and its state directory, on the server, as root, after its
// download.
const installSteps = "install -m 0755 mylab-worker /usr/local/bin/mylab-worker\n" +
	"useradd --system --no-create-home --shell /usr/sbin/nologin --groups docker mylab-worker\n" +
	"install -d -m 0700 -o mylab-worker -g mylab-worker /var/lib/mylab-worker"

// dockerAccessStep is the manual way's command that lets the worker of a
// bare-metal project's server manage its containers.
const dockerAccessStep = "usermod --append --groups docker mylab-worker"

// registerText returns the command that registers the worker of the server
// with serverID, against the master at workerURL: with --allow-insecure
// over plain HTTP, which only development allows.
func registerText(workerURL, serverID string) string {
	cmd := "read -rs JOIN && printf '%s\\n' \"$JOIN\" | runuser -u mylab-worker -- mylab-worker register \\\n" +
		"  --master-url " + workerURL + " --server-id " + serverID
	if strings.HasPrefix(workerURL, "http://") {
		cmd += " --allow-insecure"
	}
	return cmd
}

// workerURL is the URL that the workers reach the master at, which the
// manual way's commands give them.
func (s *server) workerURL() string {
	return strings.TrimSuffix(s.cfg.WorkerURL, "/")
}

// loadInstall returns Install workers, filled with form, if posted: the
// form of worker-install's run, which goes back to the workers, and the
// manual way. A viewer who lacks a permission that the run needs gets the
// 403 page, which names them; should the API fail, it answers with
// failPage. Either way, ok is false.
func (s *server) loadInstall(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject, form url.Values, posted bool) (startRunView, startRunRequest, bool) {
	sv, in, ok := s.loadBuiltinRun(w, r, v, proj, workerInstallKey, form, posted)
	if !ok {
		return sv, in, false
	}
	sv.form.action, sv.back, sv.title = proj.installWorkersPath(), proj.workersPath(), "Install workers"
	iv := installView{tokensPath: proj.joinTokensPath(), hasCluster: proj.hasCluster(), bareMetal: proj.isBareMetal()}
	for _, pl := range workerPlatforms {
		sum, err := v.api.workerChecksum(pl.os, pl.arch)
		if err != nil {
			if isUnauthenticated(err) {
				s.toSignIn(w, r, true)
				return sv, in, false
			}
			iv.downloads = nil
			if e, ok := asAPIError(err); ok && e.code == "worker_binaries_unavailable" {
				iv.unavailable = sentence(e.detail)
			} else {
				a, _ := s.failure(r, err)
				iv.unavailable = a.message
			}
			break
		}
		iv.downloads = append(iv.downloads, workerDownload{platform: pl, path: proj.workerDownloadPath(pl.os, pl.arch), sha256: sum})
	}
	if sv.form.servers == nil {
		iv.registers = []registerCommand{{id: "register", text: registerText(s.workerURL(), "SERVER_ID")}}
	}
	for i, srv := range sv.form.servers {
		iv.registers = append(iv.registers, registerCommand{
			id: "register-" + strconv.Itoa(i), server: srv.name, text: registerText(s.workerURL(), srv.check.value),
		})
	}
	sv.page = func(p page, sv startRunView) templ.Component {
		iv.run = sv
		return installWorkersPage(p, iv)
	}
	return sv, in, true
}

// newWorkerInstall serves GET /projects/{id}/workers/install: the form
// that starts worker-install on the project's servers, and the manual way.
func (s *server) newWorkerInstall(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	sv, _, ok := s.loadInstall(w, r, v, proj, url.Values{}, false)
	if !ok {
		return
	}
	s.render(w, r, http.StatusOK, sv.render(s.newPage(r, v, sv.pageTitle())))
}

// startWorkerInstall serves POST /projects/{id}/workers/install: it starts
// worker-install, as postRun does, and goes to the run's output.
func (s *server) startWorkerInstall(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	form, ok := readForm(w, r)
	if !ok {
		return
	}
	sv, in, ok := s.loadInstall(w, r, v, proj, form, true)
	if !ok {
		return
	}
	s.postRun(w, r, v, sv, in, form)
}

// workerDownload serves GET /projects/{id}/workers/downloads/{os}/{arch}:
// the master's worker for the platform, as a download named mylab-worker,
// which its checksum names too, so that sha256sum -c checks it.
func (s *server) workerDownload(w http.ResponseWriter, r *http.Request, v *viewer, _ apiProject) {
	pl := workerPlatform{os: r.PathValue("os"), arch: r.PathValue("arch")}
	if !slices.Contains(workerPlatforms, pl) {
		s.notFound(w, r, v)
		return
	}
	b, header, err := v.api.raw(workerDownloadAPIPath(pl.os, pl.arch), "application/octet-stream")
	if err != nil {
		s.failPage(w, r, v, err)
		return
	}
	h := w.Header()
	h.Set("Content-Type", "application/octet-stream")
	h.Set("Cache-Control", "no-store")
	h.Set("Content-Disposition", `attachment; filename="mylab-worker"`)
	h.Set("Content-Length", strconv.Itoa(len(b)))
	if sum := header.Get("X-Checksum-Sha256"); sum != "" {
		h.Set("X-Checksum-Sha256", sum)
	}
	_, _ = w.Write(b)
}
