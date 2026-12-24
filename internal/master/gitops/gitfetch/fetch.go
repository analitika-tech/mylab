// Package gitfetch fetches the files of a git repository's branch for the
// syncs of GitOps (GIT-01, DESIGN §6.4): the branch's head, shallow, and
// only the folders that the bindings read.
//
// It speaks git's upload-pack protocol, v0 and v1, over SSH and over smart
// HTTP, with go-git's encoders and packfile parser and its own transports,
// so that every connection goes through the master's address guard
// (internal/master/egress), an SSH one accepts only the pinned host key,
// and nothing is read from the master's environment: no SSH config, agent
// or known_hosts, and no proxy. The image has no git binary.
//
// A fetch reads the branch's head from the server's advertisement, and
// stops there when it's the commit that the last sync fetched. Otherwise,
// it asks for the head's commit and trees alone, with depth 1 and the
// filter blob:none, when the server can filter and serves objects that a
// reference reaches by their IDs (allow-reachable-sha1-in-want, as Forgejo,
// Gitea and GitLab do); then for the blobs of the folders, by their IDs.
// A server that can't gets the head's whole tree, with depth 1. Whatever
// comes is held in memory, within the limits: the pack's bytes, and the
// objects' once inflated; the number of files in the folders; and each
// file's size, above which a file is skipped.
package gitfetch

import (
	"cmp"
	"context"
	"crypto/x509"
	"errors"
	"io"
	"net"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/filemode"
	"github.com/go-git/go-git/v5/plumbing/format/packfile"
	"github.com/go-git/go-git/v5/plumbing/object"
	"github.com/go-git/go-git/v5/plumbing/protocol/packp"
	"github.com/go-git/go-git/v5/plumbing/protocol/packp/capability"
	"github.com/go-git/go-git/v5/plumbing/protocol/packp/sideband"
	"github.com/go-git/go-git/v5/storage/memory"
	"golang.org/x/crypto/ssh"

	"github.com/analitika-tech/mylab/internal/master/egress"
	"github.com/analitika-tech/mylab/internal/platform/secret"
)

// Limits bound what a fetch holds.
type Limits struct {
	// Bytes bounds the pack that the server sends, and the objects once
	// inflated, each in all.
	Bytes int64
	// Files bounds the files in the folders.
	Files int
	// FileBytes is the size of the largest file that a fetch reads: a
	// larger one is skipped.
	FileBytes int64
}

// DefaultLimits are GIT-01's: 100 MB, 10,000 files, 1 MB a file.
var DefaultLimits = Limits{Bytes: 100 << 20, Files: 10_000, FileBytes: 1 << 20}

// The default times of a fetch.
const (
	// DefaultTimeout bounds a whole fetch.
	DefaultTimeout = 2 * time.Minute
	// DefaultConnectTimeout bounds the TCP connection.
	DefaultConnectTimeout = 10 * time.Second
	// DefaultHandshakeTimeout bounds an SSH or a TLS handshake.
	DefaultHandshakeTimeout = 15 * time.Second
)

// maxAdvertisement bounds a server's advertisement of its references.
const maxAdvertisement = 16 << 20

// maxSubject is the length of the longest commit subject that a fetch
// keeps, in bytes.
const maxSubject = 200

// Client fetches. Its zero value fetches with the defaults, through the
// master's address guard. It's safe for concurrent use.
type Client struct {
	Limits           Limits
	Timeout          time.Duration
	ConnectTimeout   time.Duration
	HandshakeTimeout time.Duration
	// Allowed reports whether a fetch may connect to an address:
	// egress.Allowed when it's nil. Tests allow loopback.
	Allowed func(netip.Addr) bool
	// RootCAs are the CAs that HTTPS trusts: the system's when it's nil.
	RootCAs *x509.CertPool
}

func (c *Client) limits() Limits {
	if c.Limits == (Limits{}) {
		return DefaultLimits
	}
	return c.Limits
}

func (c *Client) timeout() time.Duration { return cmp.Or(c.Timeout, DefaultTimeout) }
func (c *Client) connectTimeout() time.Duration {
	return cmp.Or(c.ConnectTimeout, DefaultConnectTimeout)
}
func (c *Client) handshakeTimeout() time.Duration {
	return cmp.Or(c.HandshakeTimeout, DefaultHandshakeTimeout)
}

func (c *Client) dialer() *net.Dialer {
	allowed := c.Allowed
	if allowed == nil {
		allowed = egress.Allowed
	}
	d := egress.Dialer(allowed)
	d.Timeout = c.connectTimeout()
	return d
}

func (c *Client) dial(ctx context.Context, address string) (net.Conn, error) {
	return c.dialer().DialContext(ctx, "tcp", address)
}

// Credentials are what a fetch signs in with: an SSH key for ssh://, or
// nothing, or a user and a token, for HTTP.
type Credentials struct {
	Signer   ssh.Signer
	Username string
	// Token is HTTP's password, such as a forge's access token. The fetch
	// reads it and doesn't keep it: the caller wipes it.
	Token secret.Value
}

// Request is a fetch to make.
type Request struct {
	Endpoint    Endpoint
	Branch      string
	Credentials Credentials
	// HostKey is an ssh:// repository's pinned host key: the only one
	// accepted. Without one, any is, and Result.HostKey says which.
	HostKey ssh.PublicKey
	// Known is the commit that the last fetch got: when the head is still
	// that one, the fetch stops at the advertisement. "" fetches anyway.
	Known string
	// Folders are the folders whose files to read, each relative to the
	// repository's root and ending in "/", or "" for the root itself.
	Folders []string
	// HeadOnly stops the fetch at the advertisement: the result has the
	// head alone, and whether it's Known.
	HeadOnly bool
}

// Result is what a fetch got.
type Result struct {
	// Commit is the branch's head, as 40 hexadecimal digits.
	Commit string
	// Unchanged reports whether the head is Request.Known: then nothing
	// else was fetched, and the fields below are empty.
	Unchanged bool
	// Subject is the first line of the commit's message, up to 200 bytes.
	Subject string
	// CommittedAt is the commit's committer time.
	CommittedAt time.Time
	// HostKey is the host key that an SSH server presented, accepted.
	HostKey ssh.PublicKey
	// Files are the regular files in the folders, in the order of their
	// paths, but those that Skipped lists.
	Files []File
	// Skipped are the folders' entries that aren't read, in the order of
	// their paths.
	Skipped []Skipped
	// Missing are the folders that the commit doesn't have.
	Missing []string
}

// File is a file of a folder.
type File struct {
	// Path is the file's path from the repository's root.
	Path string
	// Hash is git's ID of its content, as 40 hexadecimal digits.
	Hash    string
	Size    int64
	Content []byte
}

// The reasons why an entry is skipped.
const (
	SkippedSymlink   = "symlink"
	SkippedSubmodule = "submodule"
	SkippedTooLarge  = "too_large"
)

// Skipped is an entry of a folder that isn't read: a symbolic link, a
// submodule, or a file over Limits.FileBytes.
type Skipped struct {
	Path   string
	Reason string
	// Size is a file's, for SkippedTooLarge.
	Size int64
}

// conn is one way of speaking upload-pack with a server.
type conn interface {
	// refs returns the server's advertisement.
	refs(ctx context.Context) (*packp.AdvRefs, error)
	// uploadPack sends the request, and returns the server's answer.
	uploadPack(ctx context.Context, req *packp.UploadPackRequest) (io.ReadCloser, error)
	close()
}

// Fetch fetches the request's folders at its branch's head. A fetch that
// fails returns an *Error; its Result has the host key that an SSH server
// presented, if it got that far.
func (c *Client) Fetch(ctx context.Context, req Request) (Result, error) {
	ctx, cancel := context.WithTimeout(ctx, c.timeout())
	defer cancel()
	var (
		res Result
		cn  conn
	)
	switch req.Endpoint.Scheme {
	case SchemeSSH:
		sc, presented, err := c.dialSSH(ctx, req)
		res.HostKey = presented
		if err != nil {
			return res, err
		}
		cn = sc
	case SchemeHTTPS, SchemeHTTP:
		cn = c.openHTTP(req)
	default:
		return res, fail(CodeProtocolError, "the scheme "+req.Endpoint.Scheme+" isn't fetched", nil)
	}
	stop := context.AfterFunc(ctx, cn.close)
	defer func() {
		if stop() {
			cn.close()
		}
	}()

	adv, err := cn.refs(ctx)
	if err != nil {
		return res, err
	}
	head, ok := adv.References[plumbing.NewBranchReferenceName(req.Branch).String()]
	if !ok {
		return res, fail(CodeBranchNotFound, "the repository has no branch "+req.Branch, nil)
	}
	res.Commit = head.String()
	if res.Commit == req.Known || req.HeadOnly {
		res.Unchanged = res.Commit == req.Known
		return res, nil
	}

	f := &fetch{client: c, conn: cn, caps: adv.Capabilities, store: newStore(c.limits().Bytes)}
	if err := f.fetchHead(ctx, head); err != nil {
		return res, err
	}
	commit, err := object.GetCommit(f.store, head)
	if err != nil {
		return res, fail(CodeProtocolError, "the server didn't send the head's commit", err)
	}
	res.Subject = subject(commit.Message)
	res.CommittedAt = commit.Committer.When.UTC()
	root, err := commit.Tree()
	if err != nil {
		return res, fail(CodeProtocolError, "the server didn't send the head's tree", err)
	}
	entries, skipped, missing, err := walk(f.store, root, req.Folders, c.limits().Files)
	if err != nil {
		return res, err
	}
	res.Skipped, res.Missing = skipped, missing
	if err := f.fetchBlobs(ctx, entries); err != nil {
		return res, err
	}
	for _, e := range entries {
		file, skip, err := f.read(e)
		if err != nil {
			return res, err
		}
		if skip != nil {
			res.Skipped = append(res.Skipped, *skip)
			continue
		}
		res.Files = append(res.Files, file)
	}
	slices.SortFunc(res.Skipped, func(a, b Skipped) int { return strings.Compare(a.Path, b.Path) })
	return res, nil
}

// subject returns the first line of a commit's message, up to maxSubject
// bytes, never cutting a UTF-8 sequence.
func subject(message string) string {
	line, _, _ := strings.Cut(strings.TrimSpace(message), "\n")
	line = strings.TrimSpace(line)
	if len(line) <= maxSubject {
		return line
	}
	cut := maxSubject
	for cut > 0 && line[cut]&0xC0 == 0x80 {
		cut--
	}
	return line[:cut]
}

// fetch is one fetch's exchanges with the server.
type fetch struct {
	client *Client
	conn   conn
	caps   *capability.List
	store  *store
	// partial reports whether the head was fetched without its blobs.
	partial bool
}

// request returns an upload-pack request for the wants, with the best
// capabilities that the server has, but a thin pack, whose deltas could
// refer to objects that the fetch doesn't have.
func (f *fetch) request(wants ...plumbing.Hash) *packp.UploadPackRequest {
	req := packp.NewUploadPackRequestFromCapabilities(f.caps)
	req.Capabilities.Delete(capability.ThinPack)
	if f.caps.Supports(capability.NoProgress) {
		_ = req.Capabilities.Set(capability.NoProgress)
	}
	req.Wants = wants
	return req
}

// fetchHead fetches the head's commit and trees, with depth 1, and without
// the blobs when the server can then serve them by their IDs.
func (f *fetch) fetchHead(ctx context.Context, head plumbing.Hash) error {
	req := f.request(head)
	if f.caps.Supports(capability.Shallow) {
		_ = req.Capabilities.Set(capability.Shallow)
		req.Depth = packp.DepthCommits(1)
	}
	if f.caps.Supports(capability.Filter) && f.caps.Supports(capability.AllowReachableSHA1InWant) {
		_ = req.Capabilities.Set(capability.Filter)
		req.Filter = packp.FilterBlobNone()
		f.partial = true
	}
	return f.pack(ctx, req)
}

// fetchBlobs fetches the entries' blobs that the store doesn't have, by
// their IDs.
func (f *fetch) fetchBlobs(ctx context.Context, entries []entry) error {
	var wants []plumbing.Hash
	seen := map[plumbing.Hash]bool{}
	for _, e := range entries {
		if seen[e.hash] || f.store.HasEncodedObject(e.hash) == nil {
			continue
		}
		seen[e.hash] = true
		wants = append(wants, e.hash)
	}
	if len(wants) == 0 {
		return nil
	}
	if !f.partial {
		return fail(CodeProtocolError, "the server didn't send the folders' files", nil)
	}
	return f.pack(ctx, f.request(wants...))
}

// pack sends the request, and stores the pack that answers it.
func (f *fetch) pack(ctx context.Context, req *packp.UploadPackRequest) error {
	if err := req.Validate(); err != nil {
		return fail(CodeProtocolError, "the request is invalid", err)
	}
	body, err := f.conn.uploadPack(ctx, req)
	if err != nil {
		return err
	}
	defer func() { _ = body.Close() }()
	counted := &limitedReader{r: body, left: f.client.limits().Bytes}
	resp := packp.NewUploadPackResponse(req)
	if err := resp.Decode(io.NopCloser(counted)); err != nil {
		return f.packError(ctx, err)
	}
	var data io.Reader = resp
	switch {
	case req.Capabilities.Supports(capability.Sideband64k):
		data = sideband.NewDemuxer(sideband.Sideband64k, resp)
	case req.Capabilities.Supports(capability.Sideband):
		data = sideband.NewDemuxer(sideband.Sideband, resp)
	}
	parser, err := packfile.NewParserWithStorage(packfile.NewScanner(data), f.store)
	if err != nil {
		return fail(CodeProtocolError, "the pack can't be read", err)
	}
	if _, err := parser.Parse(); err != nil {
		return f.packError(ctx, err)
	}
	return nil
}

func (f *fetch) packError(ctx context.Context, err error) error {
	limits := f.client.limits()
	switch {
	case errors.Is(err, errTooLarge):
		return fail(CodeTooLarge, "the fetch is larger than "+sizeOf(limits.Bytes)+
			": bind smaller folders, or keep large files out of the repository", err)
	case ctx.Err() != nil:
		return fail(CodeTimeout, "the fetch took longer than "+f.client.timeout().String(), err)
	case isTransport(err):
		return fail(CodeUnreachable, "the connection closed during the fetch", err)
	}
	return fail(CodeProtocolError, "the server's pack can't be read, or it reported an error", err)
}

// read reads an entry's blob, or skips it when it's too large.
func (f *fetch) read(e entry) (File, *Skipped, error) {
	obj, err := f.store.EncodedObject(plumbing.BlobObject, e.hash)
	if err != nil {
		return File{}, nil, fail(CodeProtocolError, "the server didn't send the file "+e.path, err)
	}
	if obj.Size() > f.client.limits().FileBytes {
		return File{}, &Skipped{Path: e.path, Reason: SkippedTooLarge, Size: obj.Size()}, nil
	}
	r, err := obj.Reader()
	if err != nil {
		return File{}, nil, fail(CodeProtocolError, "the file "+e.path+" can't be read", err)
	}
	defer func() { _ = r.Close() }()
	content, err := io.ReadAll(r)
	if err != nil {
		return File{}, nil, fail(CodeProtocolError, "the file "+e.path+" can't be read", err)
	}
	return File{Path: e.path, Hash: e.hash.String(), Size: obj.Size(), Content: content}, nil, nil
}

// entry is a regular file of a folder, to read.
type entry struct {
	path string
	hash plumbing.Hash
}

// walk lists the regular files of the folders of the tree, each once, in
// the order of their paths, with the entries that it skips and the folders
// that the tree doesn't have. More than maxFiles files is CodeTooManyFiles.
func walk(st *store, root *object.Tree, folders []string, maxFiles int) ([]entry, []Skipped, []string, error) {
	files := map[string]entry{}
	skipped := map[string]Skipped{}
	var missing []string
	for _, folder := range folders {
		t := root
		if name := strings.TrimSuffix(folder, "/"); name != "" {
			sub, err := root.Tree(name)
			if errors.Is(err, object.ErrDirectoryNotFound) {
				missing = append(missing, folder)
				continue
			}
			if err != nil {
				return nil, nil, nil, fail(CodeProtocolError, "the folder "+folder+" can't be read", err)
			}
			t = sub
		}
		err := walkTree(st, t, folder, func(p string, e object.TreeEntry) error {
			switch e.Mode {
			case filemode.Regular, filemode.Executable, filemode.Deprecated:
				files[p] = entry{path: p, hash: e.Hash}
				if len(files) > maxFiles {
					return fail(CodeTooManyFiles, "the folders hold more than "+itoa(maxFiles)+" files: bind smaller folders", nil)
				}
			case filemode.Symlink:
				skipped[p] = Skipped{Path: p, Reason: SkippedSymlink}
			case filemode.Submodule:
				skipped[p] = Skipped{Path: p, Reason: SkippedSubmodule}
			}
			return nil
		})
		if err != nil {
			return nil, nil, nil, err
		}
	}
	entries := make([]entry, 0, len(files))
	for _, e := range files {
		entries = append(entries, e)
	}
	slices.SortFunc(entries, func(a, b entry) int { return strings.Compare(a.path, b.path) })
	skips := make([]Skipped, 0, len(skipped))
	for _, s := range skipped {
		skips = append(skips, s)
	}
	return entries, skips, missing, nil
}

// walkTree calls fn with each entry of the tree and its subtrees, but the
// subtrees themselves, and its path, which starts with prefix.
func walkTree(st *store, t *object.Tree, prefix string, fn func(string, object.TreeEntry) error) error {
	for _, e := range t.Entries {
		p := prefix + e.Name
		if e.Mode == filemode.Dir {
			sub, err := object.GetTree(st, e.Hash)
			if err != nil {
				return fail(CodeProtocolError, "the server didn't send the folder "+p+"/", err)
			}
			if err := walkTree(st, sub, p+"/", fn); err != nil {
				return err
			}
			continue
		}
		if err := fn(p, e); err != nil {
			return err
		}
	}
	return nil
}

// errTooLarge is a fetch over Limits.Bytes.
var errTooLarge = errors.New("gitfetch: the fetch is over its limit")

// store holds a fetch's objects in memory, up to a number of bytes,
// inflated.
type store struct {
	*memory.Storage
	left int64
}

func newStore(limit int64) *store {
	return &store{Storage: memory.NewStorage(), left: limit}
}

// SetEncodedObject stores an object, unless it's over the limit.
func (s *store) SetEncodedObject(o plumbing.EncodedObject) (plumbing.Hash, error) {
	s.left -= o.Size()
	if s.left < 0 {
		return plumbing.ZeroHash, errTooLarge
	}
	return s.Storage.SetEncodedObject(o)
}

// limitedReader reads up to a number of bytes, and fails with errTooLarge
// beyond them.
type limitedReader struct {
	r    io.Reader
	left int64
}

func (l *limitedReader) Read(p []byte) (int, error) {
	if l.left < 0 {
		return 0, errTooLarge
	}
	if int64(len(p)) > l.left+1 {
		p = p[:l.left+1]
	}
	n, err := l.r.Read(p)
	l.left -= int64(n)
	if l.left < 0 {
		return n, errTooLarge
	}
	return n, err
}

func sizeOf(n int64) string {
	switch {
	case n >= 1<<20 && n%(1<<20) == 0:
		return itoa(int(n>>20)) + " MB"
	case n >= 1<<10 && n%(1<<10) == 0:
		return itoa(int(n>>10)) + " KB"
	}
	return itoa(int(n)) + " bytes"
}

func itoa(n int) string {
	return strconv.Itoa(n)
}
