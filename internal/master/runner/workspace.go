package runner

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/crypto/ssh"

	"github.com/analitika-tech/myLab/internal/master/ids"
	"github.com/analitika-tech/myLab/internal/master/servers"
)

// The files and directories of a workspace, which is the run's working
// directory and its HOME.
const (
	configFile     = "ansible.cfg"
	inventoryFile  = "inventory.json"
	knownHostsFile = "known_hosts"
	playbookFile   = "playbook.yml"
	extraVarsFile  = "extra-vars.yml"
	limitFile      = "limit.txt"
	// keysDir holds the private keys, each named by its SSH key's ID.
	keysDir = "keys"
	// tmpDir is Ansible's local temporary directory, and controlDir holds
	// SSH's control sockets.
	tmpDir     = "tmp"
	controlDir = "cp"
)

// sshPort is SSH's port, which a known_hosts line leaves out.
const sshPort = 22

// The rules of servers (RES-02) that checkJob checks again.
var (
	// dnsLabel is a server's name, and each label of a DNS name.
	dnsLabel = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)
	// sshUser is a server's SSH user.
	sshUser = regexp.MustCompile(`^[a-z_][a-z0-9_-]{0,31}$`)
	// number is a DNS name's last label that would make it an IP address.
	number = regexp.MustCompile(`^([0-9]+|0x[0-9a-f]*)$`)
)

// checkJob checks job before anything of it is written. Its servers' fields
// go into files that Ansible and SSH parse, so the runner checks the rules
// of servers (RES-02) again: no value can leave its place in a file, or
// carry a template that Ansible would render, as only letters, digits and
// a few punctuation characters pass.
func checkJob(job Job) error {
	if !ids.Valid(job.RunID) {
		return fmt.Errorf("runner: invalid run ID %q", job.RunID)
	}
	invalid := func(format string, args ...any) error {
		return fmt.Errorf("runner: run %s: invalid job: %s", job.RunID, fmt.Sprintf(format, args...))
	}
	switch {
	case job.Mode != ModeRun && job.Mode != ModeCheck:
		return invalid("invalid mode %q", job.Mode)
	case job.Timeout < 0:
		return invalid("negative timeout %s", job.Timeout)
	}
	names := make(map[string]bool, len(job.Targets))
	for _, t := range job.Targets {
		if err := checkTarget(t); err != nil {
			return invalid("server %q: %v", t.Name, err)
		}
		if names[t.Name] {
			return invalid("two servers are named %q", t.Name)
		}
		names[t.Name] = true
		if len(job.Keys[t.SSHKeyID].Reveal()) == 0 {
			return invalid("server %q: no private key for its SSH key %s", t.Name, t.SSHKeyID)
		}
	}
	for _, name := range job.Limit {
		if !names[name] && (name != Localhost || !job.OnMaster) {
			return invalid("the limit names %q, which isn't a server of the job", name)
		}
	}
	return nil
}

// checkTarget checks a server's fields.
func checkTarget(t servers.Target) error {
	switch {
	case !ids.Valid(t.ID):
		return errors.New("invalid ID")
	case !dnsLabel.MatchString(t.Name):
		return errors.New("the name isn't a DNS label")
	case !slices.Contains(servers.ClusterRoles, t.ClusterRole):
		return fmt.Errorf("invalid cluster role %q", t.ClusterRole)
	case !validAddress(t.Address):
		return errors.New("the address isn't an IP address or a DNS name in canonical form")
	case t.Port < 1 || t.Port > 65535:
		return fmt.Errorf("invalid port %d", t.Port)
	case !sshUser.MatchString(t.SSHUser):
		return errors.New("invalid SSH user")
	case !ids.Valid(t.SSHKeyID):
		return errors.New("invalid SSH key ID")
	}
	_, err := hostKey(t.HostKey)
	return err
}

// validAddress reports whether address is an IP address in canonical form,
// without a zone, or a DNS name in lower case.
func validAddress(address string) bool {
	if ip, err := netip.ParseAddr(address); err == nil {
		return ip.Zone() == "" && ip.String() == address
	}
	labels := strings.Split(address, ".")
	if len(address) > servers.MaxAddressLength || number.MatchString(labels[len(labels)-1]) {
		return false
	}
	for _, label := range labels {
		if !dnsLabel.MatchString(label) {
			return false
		}
	}
	return true
}

// hostKey returns the pinned host key as known_hosts holds it, "type
// base64": it must be a key in exactly that form.
func hostKey(k servers.HostKey) (string, error) {
	key, _, _, _, err := ssh.ParseAuthorizedKey([]byte(k.PublicKey))
	if err != nil {
		return "", errors.New("invalid pinned host key")
	}
	line := strings.TrimSuffix(string(ssh.MarshalAuthorizedKey(key)), "\n")
	if line != k.PublicKey {
		return "", errors.New("the pinned host key isn't in the form \"type base64\"")
	}
	return line, nil
}

// file is a file of a workspace, by its path in the workspace.
type file struct {
	name string
	data []byte
}

// workspaceFiles returns the files of job's workspace at ws, in the order
// to write them: those in keysDir, then the others.
func workspaceFiles(ws string, job Job) ([]file, error) {
	inv, err := inventory(ws, job.ProjectID, job.Targets)
	if err != nil {
		return nil, err
	}
	hosts, err := knownHosts(job.Targets)
	if err != nil {
		return nil, err
	}
	var files []file
	keyIDs := make([]string, 0, len(job.Targets))
	for _, t := range job.Targets {
		keyIDs = append(keyIDs, t.SSHKeyID)
	}
	slices.Sort(keyIDs)
	for _, id := range slices.Compact(keyIDs) {
		files = append(files, file{filepath.Join(keysDir, id), job.Keys[id].Reveal()})
	}
	files = append(files,
		file{configFile, ansibleConfig(ws, job.OnMaster)},
		file{inventoryFile, inv},
		file{knownHostsFile, hosts},
		file{playbookFile, []byte(job.Playbook)},
	)
	if len(job.ExtraVars.Reveal()) > 0 {
		files = append(files, file{extraVarsFile, job.ExtraVars.Reveal()})
	}
	if len(job.Limit) > 0 {
		files = append(files, file{limitFile, []byte(strings.Join(job.Limit, "\n") + "\n")})
	}
	return files, nil
}

// sortedTargets returns targets by name.
func sortedTargets(targets []servers.Target) []servers.Target {
	return slices.SortedFunc(slices.Values(targets), func(a, b servers.Target) int {
		return strings.Compare(a.Name, b.Name)
	})
}

// hostVars are a host's variables in the inventory.
type hostVars struct {
	Host        string `json:"ansible_host"`
	Port        int    `json:"ansible_port"`
	User        string `json:"ansible_user"`
	KeyFile     string `json:"ansible_ssh_private_key_file"`
	ServerID    string `json:"mylab_server_id"`
	ClusterRole string `json:"mylab_cluster_role"`
}

// inventoryGroup is a group of the inventory.
type inventoryGroup struct {
	Hosts    map[string]any            `json:"hosts"`
	Vars     map[string]string         `json:"vars,omitempty"`
	Children map[string]inventoryGroup `json:"children,omitempty"`
}

// inventory returns inventory.json for the workspace at ws: every server as
// a host, named by its name, and the groups managers and workers, by the
// servers' cluster roles, and the project's ID as mylab_project_id, a
// variable of every host, such as for the swarm's node labels (RUN-04). A
// database server is in neither group: it's in no cluster (RES-09).
// Ansible reads it with its YAML inventory plugin, as JSON is YAML. Every
// value is encoded as a JSON string or number, never spliced in.
func inventory(ws, projectID string, targets []servers.Target) ([]byte, error) {
	all := inventoryGroup{Hosts: map[string]any{}, Vars: map[string]string{"mylab_project_id": projectID}, Children: map[string]inventoryGroup{
		"managers": {Hosts: map[string]any{}},
		"workers":  {Hosts: map[string]any{}},
	}}
	for _, t := range targets {
		all.Hosts[t.Name] = hostVars{
			Host:        t.Address,
			Port:        t.Port,
			User:        t.SSHUser,
			KeyFile:     filepath.Join(ws, keysDir, t.SSHKeyID),
			ServerID:    t.ID,
			ClusterRole: t.ClusterRole,
		}
		switch t.ClusterRole {
		case servers.ClusterRoleManager:
			all.Children["managers"].Hosts[t.Name] = struct{}{}
		case servers.ClusterRoleWorker:
			all.Children["workers"].Hosts[t.Name] = struct{}{}
		}
	}
	b, err := json.MarshalIndent(map[string]inventoryGroup{"all": all}, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(b, '\n'), nil
}

// knownHosts returns known_hosts: a line per server, by name, with its
// pinned host key, for its address alone on port 22, and for [address]:port
// on another port.
func knownHosts(targets []servers.Target) ([]byte, error) {
	var b strings.Builder
	for _, t := range sortedTargets(targets) {
		key, err := hostKey(t.HostKey)
		if err != nil {
			return nil, fmt.Errorf("server %q: %w", t.Name, err)
		}
		host := t.Address
		if t.Port != sshPort {
			host = "[" + t.Address + "]:" + strconv.Itoa(t.Port)
		}
		b.WriteString(host + " " + key + "\n")
	}
	return []byte(b.String()), nil
}

// ansibleConfig returns ansible.cfg for the workspace at ws. SSH reads no
// configuration file and no other known_hosts, and refuses a host whose key
// isn't the pinned one.
//
// With onMaster, Ansible's temporary directory on each host is in $HOME,
// which the host's shell expands: the workspace on the master, and the SSH
// user's home on a server, as ever. By default it's in ~, which Ansible looks
// up in passwd: there, a run uid has no home.
//
// ws is safe to write unquoted: MYLAB_RUNS_DIR is a path of letters,
// digits, '.', '_', '-' and '/', and the run ID a UUID.
func ansibleConfig(ws string, onMaster bool) []byte {
	remoteTmp := ""
	if onMaster {
		remoteTmp = "remote_tmp = $HOME/.ansible/tmp\n"
	}
	return fmt.Appendf(nil, `[defaults]
inventory = %s
host_key_checking = True
retry_files_enabled = False
interpreter_python = auto_silent
forks = 10
timeout = 30
local_tmp = %s
%s
[ssh_connection]
ssh_args = -F /dev/null -o UserKnownHostsFile=%s -o GlobalKnownHostsFile=/dev/null -o StrictHostKeyChecking=yes -o CheckHostIP=no -o IdentitiesOnly=yes -o ControlMaster=auto -o ControlPersist=30s
control_path_dir = %s
pipelining = True

[inventory]
enable_plugins = yaml
`, inventoryFile, filepath.Join(ws, tmpDir), remoteTmp, filepath.Join(ws, knownHostsFile), filepath.Join(ws, controlDir))
}

// prepare creates job's workspace at ws, and gives it to uid when runs are
// isolated: first everything in it, then ws itself. It reports whether it
// created ws, which is then the caller's to discard when it fails.
func (r *Runner) prepare(m mode, ws string, job Job, uid int) (created bool, err error) {
	files, err := workspaceFiles(ws, job)
	if err != nil {
		return false, err
	}
	if err := os.Mkdir(ws, 0o700); err != nil {
		return false, err
	}
	dirs := []string{keysDir, tmpDir, controlDir}
	for _, dir := range dirs {
		if err := os.Mkdir(filepath.Join(ws, dir), 0o700); err != nil {
			return true, err
		}
	}
	for _, f := range files {
		if err := writeFile(filepath.Join(ws, f.name), f.data); err != nil {
			return true, err
		}
	}
	if m != isolated {
		return true, nil
	}
	for _, f := range files {
		if err := os.Lchown(filepath.Join(ws, f.name), uid, uid); err != nil {
			return true, err
		}
	}
	for _, dir := range append(dirs, "") {
		if err := os.Lchown(filepath.Join(ws, dir), uid, uid); err != nil {
			return true, err
		}
	}
	return true, nil
}

// writeFile writes a new file at path, with mode 0600. It never follows a
// symbolic link, nor overwrites a file.
func writeFile(path string, data []byte) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600) //nolint:gosec // G304: the path is the workspace's.
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	return errors.Join(err, f.Close())
}

// discard deletes the workspace at ws after its preparation failed, before
// any process of the run started. With isolation, the master takes back
// what it gave the run's uid first.
func (r *Runner) discard(m mode, ws string) error {
	if m == isolated {
		return r.reclaim(ws)
	}
	return removeTree(ws)
}

// reclaim deletes ws, a workspace that no process of its run's uid ever
// ran in: the master takes back, with CAP_CHOWN, every file and directory
// in it that it gave the uid, from ws down, and makes each directory its
// own to search, and then deletes the lot. It never follows a symbolic
// link.
func (r *Runner) reclaim(ws string) error {
	err := filepath.WalkDir(ws, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		fi, err := d.Info()
		if err != nil {
			return err
		}
		if owner, ok := ownerOf(fi); ok && owner != r.uid {
			// The master owns ws, with mode 0700, so no other uid can
			// change what's in it as the walk goes (G122).
			if err := os.Lchown(path, r.uid, r.gid); err != nil { //nolint:gosec // G122: see above.
				return err
			}
		}
		if d.IsDir() {
			// WalkDir reads a directory after this call.
			return os.Chmod(path, 0o700) //nolint:gosec // G302: a directory, which its owner must search.
		}
		return nil
	})
	if err != nil {
		return err
	}
	return os.RemoveAll(ws)
}
