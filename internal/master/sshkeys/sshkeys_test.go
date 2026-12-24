package sshkeys_test

import (
	"bytes"
	"context"
	"crypto"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/asn1"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/analitika-tech/mylab/internal/master/apperr"
	"github.com/analitika-tech/mylab/internal/master/audit"
	"github.com/analitika-tech/mylab/internal/master/ids"
	"github.com/analitika-tech/mylab/internal/master/projects"
	"github.com/analitika-tech/mylab/internal/master/rbac"
	"github.com/analitika-tech/mylab/internal/master/servers"
	"github.com/analitika-tech/mylab/internal/master/servers/sshtest"
	"github.com/analitika-tech/mylab/internal/master/sshkeys"
	"github.com/analitika-tech/mylab/internal/master/store"
	"github.com/analitika-tech/mylab/internal/master/store/queries"
	"github.com/analitika-tech/mylab/internal/master/testworld"
	"github.com/analitika-tech/mylab/internal/master/users"
	"github.com/analitika-tech/mylab/internal/platform/secret"
)

// clock is a test's time, which moves only when the test moves it.
type clock struct{ now time.Time }

func (c *clock) Now() time.Time { return c.now }

// newService returns a Service of the SSH keys of a new world, the world,
// and the Service's clock.
func newService(t *testing.T) (*sshkeys.Service, *testworld.World, *clock) {
	t.Helper()
	w := testworld.New(t)
	s := sshkeys.New(w.DB, w.RBAC, w.Keyring, w.Audit)
	c := &clock{now: store.TimeFromDB(1_767_225_600_000)}
	sshkeys.SetNow(s, c.Now)
	return s, w, c
}

// generate creates a generated key called name in the project, as the
// user.
func generate(t *testing.T, s *sshkeys.Service, u users.User, projectID, name string) sshkeys.Key {
	t.Helper()
	k, err := s.Create(testworld.As(t.Context(), u), projectID, sshkeys.NewKey{Name: name, Generate: true})
	if err != nil {
		t.Fatalf("generating the key %s: %v", name, err)
	}
	return k
}

// checkCode fails the test unless err is the application error of the kind
// with the code.
func checkCode(t *testing.T, what string, err error, kind apperr.Kind, code string) {
	t.Helper()
	e, ok := errors.AsType[*apperr.Error](err)
	if !ok || e.Kind != kind || e.Code != code {
		t.Errorf("%s: %v, want the %s error %s", what, err, kind, code)
	}
}

// checkError fails the test unless err is the application error of the
// kind with the code and the details, each "location: message", or the
// location alone when the message doesn't matter.
func checkError(t *testing.T, what string, err error, kind apperr.Kind, code string, details ...string) {
	t.Helper()
	e, ok := errors.AsType[*apperr.Error](err)
	if !ok || e.Kind != kind || e.Code != code {
		t.Errorf("%s: %v, want the %s error %s", what, err, kind, code)
		return
	}
	got := []string{}
	for i, d := range e.Details {
		if i < len(details) && details[i] == d.Location {
			got = append(got, d.Location)
		} else {
			got = append(got, d.Location+": "+d.Message)
		}
	}
	if details == nil {
		details = []string{}
	}
	if !slices.Equal(got, details) {
		t.Errorf("%s: the details of %s are %q, want %q", what, code, got, details)
	}
}

// event is an audit event about an SSH key, as checkEvents wants it.
type event struct {
	action audit.Action
	// actorID is the ID of the user who acted.
	actorID string
	// keyID is the ID of the key.
	keyID string
	// details is the JSON of the event's details.
	details string
}

// createdDetails returns the details of the ssh_key.created event of k.
func createdDetails(k sshkeys.Key, generated bool) string {
	return fmt.Sprintf(`{"key_type": %q, "fingerprint": %q, "generated": %t}`, k.Type, k.Fingerprint, generated)
}

// checkEvents fails the test unless the ssh_key.* events of the project are
// the wanted ones, newest first, each a success.
func checkEvents(t *testing.T, w *testworld.World, projectID string, want ...event) {
	t.Helper()
	entries, err := w.Audit.List(t.Context(), audit.Filter{ProjectID: projectID, ActionPrefix: "ssh_key."}, "", 100)
	if err != nil {
		t.Fatal(err)
	}
	// Each event as a line: what, how it ended, by whom, in which project,
	// to what, and the details as canonical JSON.
	line := func(action audit.Action, outcome audit.Outcome, actor audit.Actor, projectID, targetType, targetID string, details []byte) string {
		var v any
		if err := json.Unmarshal(details, &v); err != nil {
			t.Fatalf("the details %s: %v", details, err)
		}
		canonical, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return fmt.Sprintf("%s %s by %s:%s in %s on %s:%s %s",
			action, outcome, actor.Type, actor.ID, projectID, targetType, targetID, canonical)
	}
	got, wanted := []string{}, []string{}
	for _, e := range entries {
		got = append(got, line(e.Action, e.Outcome, audit.Actor{Type: e.Actor.Type, ID: e.Actor.ID},
			e.ProjectID, e.TargetType, e.TargetID, e.Details))
	}
	for _, e := range want {
		wanted = append(wanted, line(e.action, audit.Success, audit.Actor{Type: audit.ActorUser, ID: e.actorID},
			projectID, sshkeys.TargetType, e.keyID, []byte(e.details)))
	}
	if !slices.Equal(got, wanted) {
		t.Errorf("the project's ssh_key.* events are, newest first:\n%s\nwant:\n%s",
			strings.Join(got, "\n"), strings.Join(wanted, "\n"))
	}
}

// checkPrivateKey fails the test unless the stored private key of k is the
// private key of pub, in OpenSSH's format, with k's comment alone, and
// Signer signs with it.
func checkPrivateKey(t *testing.T, s *sshkeys.Service, k sshkeys.Key, pub ssh.PublicKey) {
	t.Helper()
	// Neither PrivateKey nor Signer checks a permission: the context
	// carries no principal.
	pk, err := s.PrivateKey(t.Context(), k.ProjectID, k.ID)
	if err != nil {
		t.Errorf("the private key of %s: %v", k.Name, err)
		return
	}
	defer pk.Wipe()
	block, rest := pem.Decode(pk.Reveal())
	if block == nil || block.Type != "OPENSSH PRIVATE KEY" || len(block.Headers) != 0 || len(bytes.TrimSpace(rest)) != 0 {
		t.Errorf("the private key of %s isn't one OPENSSH PRIVATE KEY block", k.Name)
		return
	}
	// The private section, which holds the comment, isn't encrypted. The
	// comment of an imported key is replaced.
	if !bytes.Contains(block.Bytes, ssh.Marshal(struct{ Comment string }{"mylab:" + k.ID})) ||
		bytes.Contains(block.Bytes, []byte("laptop")) {
		t.Errorf("the private key of %s doesn't have the comment mylab:%s, and that alone", k.Name, k.ID)
	}
	signer, err := ssh.ParsePrivateKey(pk.Reveal())
	if err != nil || !bytes.Equal(signer.PublicKey().Marshal(), pub.Marshal()) {
		t.Errorf("the private key of %s: %v; want the private key of %s", k.Name, err, authorizedKey(pub))
		return
	}
	signer, err = s.Signer(t.Context(), k.ProjectID, k.ID)
	if err != nil {
		t.Errorf("the signer of %s: %v", k.Name, err)
		return
	}
	data := []byte("sign in as mylab")
	sig, err := signer.Sign(rand.Reader, data)
	if err != nil {
		t.Errorf("the signer of %s: %v", k.Name, err)
	} else if err := pub.Verify(data, sig); err != nil {
		t.Errorf("the signature of the signer of %s: %v", k.Name, err)
	}
}

// databaseFiles returns the bytes of the database's files.
func databaseFiles(t *testing.T, w *testworld.World) []byte {
	t.Helper()
	var raw []byte
	for _, suffix := range []string{"", "-wal", "-shm"} {
		b, err := os.ReadFile(w.DB.Path() + suffix) //nolint:gosec // G304: the test's own database.
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
		raw = append(raw, b...)
	}
	return raw
}

func TestGenerate(t *testing.T) {
	s, w, c := newService(t)
	owner := w.User(t)
	p := w.Project(t, owner)
	ctx := testworld.As(t.Context(), owner)

	const description = "Signs in to the **staging** servers."
	k, err := s.Create(ctx, p, sshkeys.NewKey{Name: " deploy\t", Description: description, Generate: true})
	if err != nil {
		t.Fatal(err)
	}
	pub, comment, _, rest, err := ssh.ParseAuthorizedKey([]byte(k.PublicKey))
	if err != nil || comment != "mylab:"+k.ID || len(rest) != 0 || pub.Type() != ssh.KeyAlgoED25519 {
		t.Fatalf("the public key %q: %v; want an Ed25519 key, with the comment mylab:%s", k.PublicKey, err, k.ID)
	}
	want := sshkeys.Key{
		ID: k.ID, ProjectID: p, Name: "deploy", Description: description, Type: sshkeys.TypeEd25519,
		PublicKey: authorizedKey(pub) + " mylab:" + k.ID, Fingerprint: ssh.FingerprintSHA256(pub),
		CreatedAt: c.now, CreatedBy: owner.ID, UpdatedAt: c.now, UpdatedBy: owner.ID,
	}
	if k != want || !ids.Valid(k.ID) {
		t.Errorf("Create = %+v, want %+v", k, want)
	}
	if got, err := s.Get(ctx, p, k.ID); err != nil || got != want {
		t.Errorf("Get = %+v, %v, want %+v", got, err, want)
	}
	checkPrivateKey(t, s, k, pub)
	checkEvents(t, w, p, event{audit.SSHKeyCreated, owner.ID, k.ID, createdDetails(k, true)})

	// Each generated key is new.
	other := generate(t, s, owner, p, "other")
	if other.ID == k.ID || other.Fingerprint == k.Fingerprint {
		t.Errorf("the second generated key is %+v, the same as the first", other)
	}
}

// The private keys of the types that the master accepts import from each
// of their formats. Each is converted to OpenSSH's format, with the
// comment mylab:<ID>.
func TestImport(t *testing.T) {
	s, w, c := newService(t)
	owner := w.User(t)
	p := w.Project(t, owner)
	ctx := testworld.As(t.Context(), owner)
	k := keys()
	ed25519Key := openSSH(t, k.ed25519, "laptop")
	// Explicit parameters as other encoders may write them: without the
	// seed and the cofactor, with the base point compressed, and the
	// leading zeros of the coefficients dropped.
	minimal := explicitParams(elliptic.P521())
	minimal.Curve.Seed, minimal.Cofactor = asn1.BitString{}, nil
	minimal.Curve.A, minimal.Curve.B = bytes.TrimLeft(minimal.Curve.A, "\x00"), bytes.TrimLeft(minimal.Curve.B, "\x00")
	p521 := elliptic.P521().Params()
	minimal.Base = elliptic.MarshalCompressed(elliptic.P521(), p521.Gx, p521.Gy)

	tests := []struct {
		name string
		in   []byte
		// key is the key that in holds.
		key     crypto.Signer
		keyType string
	}{
		{"Ed25519 in OpenSSH's format", ed25519Key, k.ed25519, sshkeys.TypeEd25519},
		{"Ed25519 in PKCS #8", pkcs8(t, k.ed25519), k.ed25519, sshkeys.TypeEd25519},
		{"Ed25519 with CRLF line breaks", bytes.ReplaceAll(ed25519Key, []byte("\n"), []byte("\r\n")), k.ed25519,
			sshkeys.TypeEd25519},
		// As openssl pkcs12 writes it.
		{"Ed25519 with text around it", slices.Concat([]byte("Bag Attributes\n    friendlyName: laptop\n"), ed25519Key,
			[]byte("That was the key.\n")), k.ed25519, sshkeys.TypeEd25519},
		{"ECDSA P-256 in OpenSSH's format", openSSH(t, k.p256, "laptop"), k.p256, sshkeys.TypeECDSAP256},
		{"ECDSA P-256 in PKCS #8", pkcs8(t, k.p256), k.p256, sshkeys.TypeECDSAP256},
		{"ECDSA P-256 in SEC 1", sec1(t, k.p256), k.p256, sshkeys.TypeECDSAP256},
		// As openssl ecparam -genkey writes it.
		{"ECDSA P-256 in SEC 1 after its EC PARAMETERS",
			slices.Concat(pemBlock("EC PARAMETERS", derOf(t, oidP256)), sec1(t, k.p256)), k.p256, sshkeys.TypeECDSAP256},
		{"ECDSA P-384 in OpenSSH's format", openSSH(t, k.p384, "laptop"), k.p384, sshkeys.TypeECDSAP384},
		{"ECDSA P-384 in PKCS #8", pkcs8(t, k.p384), k.p384, sshkeys.TypeECDSAP384},
		{"ECDSA P-384 in SEC 1", sec1(t, k.p384), k.p384, sshkeys.TypeECDSAP384},
		{"ECDSA P-521 in OpenSSH's format", openSSH(t, k.p521, "laptop"), k.p521, sshkeys.TypeECDSAP521},
		{"ECDSA P-521 in PKCS #8", pkcs8(t, k.p521), k.p521, sshkeys.TypeECDSAP521},
		{"ECDSA P-521 in SEC 1", sec1(t, k.p521), k.p521, sshkeys.TypeECDSAP521},
		// As the ssh-keygen of macOS, which uses LibreSSL, writes them with
		// -m PEM and -m PKCS8.
		{"ECDSA P-256 in SEC 1 with explicit parameters", sec1Of(t, explicitParams(elliptic.P256()), scalar(t, k.p256)),
			k.p256, sshkeys.TypeECDSAP256},
		{"ECDSA P-384 in PKCS #8 with explicit parameters", pkcs8Of(t, oidECDSA, explicitParams(elliptic.P384()),
			ecKey(t, nil, scalar(t, k.p384))), k.p384, sshkeys.TypeECDSAP384},
		{"ECDSA P-256 in PKCS #8 with explicit parameters, inside too", pkcs8Of(t, oidECDSA,
			explicitParams(elliptic.P256()), ecKey(t, explicitParams(elliptic.P256()), scalar(t, k.p256))), k.p256,
			sshkeys.TypeECDSAP256},
		{"ECDSA P-521 in SEC 1 with minimal explicit parameters", sec1Of(t, minimal, scalar(t, k.p521)), k.p521,
			sshkeys.TypeECDSAP521},
		{"RSA in OpenSSH's format", openSSH(t, k.rsa, "laptop"), k.rsa, sshkeys.TypeRSA},
		{"RSA in PKCS #1", pkcs1(k.rsa), k.rsa, sshkeys.TypeRSA},
		{"RSA in PKCS #8", pkcs8(t, k.rsa), k.rsa, sshkeys.TypeRSA},
	}
	var events []event
	for i, tt := range tests {
		c.now = c.now.Add(time.Minute)
		name := fmt.Sprintf("key %d", i)
		nk := sshkeys.NewKey{Name: name, Description: tt.name, PrivateKey: secret.New(slices.Clone(tt.in))}
		got, err := s.Create(ctx, p, nk)
		if err != nil {
			t.Errorf("%s: Create: %v", tt.name, err)
			continue
		}
		// What the caller gave is the caller's to wipe.
		if !bytes.Equal(nk.PrivateKey.Reveal(), tt.in) {
			t.Errorf("%s: Create changed the private key that it was given", tt.name)
		}
		nk.PrivateKey.Wipe()
		pub := publicKey(t, tt.key)
		want := sshkeys.Key{
			ID: got.ID, ProjectID: p, Name: name, Description: tt.name, Type: tt.keyType,
			PublicKey: authorizedKey(pub) + " mylab:" + got.ID, Fingerprint: ssh.FingerprintSHA256(pub),
			CreatedAt: c.now, CreatedBy: owner.ID, UpdatedAt: c.now, UpdatedBy: owner.ID,
		}
		if got != want || !ids.Valid(got.ID) {
			t.Errorf("%s: Create = %+v, want %+v", tt.name, got, want)
		}
		checkPrivateKey(t, s, got, pub)
		events = append([]event{{audit.SSHKeyCreated, owner.ID, got.ID, createdDetails(want, false)}}, events...)
	}
	checkEvents(t, w, p, events...)
}

// A private key that the master doesn't accept is refused, with an error
// that says why and tells nothing of the key.
func TestImportRefuses(t *testing.T) {
	s, w, _ := newService(t)
	owner := w.User(t)
	p := w.Project(t, owner)
	ctx := testworld.As(t.Context(), owner)
	k := keys()
	const (
		unsupported = "ssh_key_unsupported"
		passphrase  = "ssh_key_passphrase_protected" //nolint:gosec // G101: an error code, not a credential.
		invalid     = "ssh_key_invalid"
	)
	// encrypted are the headers of a PEM block that a passphrase protects,
	// as openssl writes them.
	encrypted := []string{"Proc-Type", "4,ENCRYPTED", "DEK-Info", "AES-128-CBC,00112233445566778899AABBCCDDEEFF"}
	outOfRange := bytes.Repeat([]byte{0xff}, 32)
	ed25519Key := openSSH(t, k.ed25519, "laptop")
	der, _ := pem.Decode(ed25519Key)
	// The explicit parameters of P-256, but for one of them.
	const otherCurve = "is of the unsupported type ECDSA with explicit parameters of a curve other than P-256, " +
		"P-384 and P-521"
	otherBase := explicitParams(elliptic.P256())
	// A point of P-256 other than its base point: a public key.
	base, err := k.p256.PublicKey.Bytes()
	if err != nil {
		t.Fatal(err)
	}
	otherBase.Base = base
	otherOrder := explicitParams(elliptic.P256())
	otherOrder.Order.Add(otherOrder.Order, big.NewInt(2))
	otherCofactor := explicitParams(elliptic.P256())
	otherCofactor.Cofactor = big.NewInt(4)
	otherPrime := explicitParams(elliptic.P256())
	otherPrime.FieldID.Parameters = new(big.Int).Sub(elliptic.P256().Params().P, big.NewInt(2))
	otherA := explicitParams(elliptic.P256())
	otherA.Curve.A[len(otherA.Curve.A)-1] ^= 1
	otherB := explicitParams(elliptic.P256())
	otherB.Curve.B[len(otherB.Curve.B)-1] ^= 1
	// The [0] of a SEC 1 key holds one ECParameters: these are followed by
	// a NULL.
	trailing := asn1.RawValue{FullBytes: slices.Concat(derOf(t, explicitParams(elliptic.P256())), []byte{5, 0})}
	// An OID of 80 characters: errors name at most 64 of what the key says.
	oidLong := asn1.ObjectIdentifier{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16, 17, 18, 19, 20, 21, 22,
		23, 24, 25, 26, 27, 28, 29, 30}
	// Over the field of sect233k1, of characteristic two, whose basis is a
	// trinomial.
	binaryField := explicitParams(elliptic.P256())
	binaryField.FieldID.FieldType = asn1.ObjectIdentifier{1, 2, 840, 10045, 1, 2}
	binaryField.FieldID.Parameters = struct {
		M     int
		Basis asn1.ObjectIdentifier
		K     int
	}{233, asn1.ObjectIdentifier{1, 2, 840, 10045, 1, 2, 3, 2}, 74}

	tests := []struct {
		name string
		in   []byte
		code string
		// message is what the error says of body.private_key.
		message string
	}{
		// Types that the master doesn't accept, named, whatever the
		// format, and whether or not a passphrase protects the key.
		{"1024-bit RSA in OpenSSH's format", openSSH(t, k.rsa1024, ""), unsupported,
			"is of the unsupported type 1024-bit RSA"},
		{"1024-bit RSA in PKCS #1", pkcs1(k.rsa1024), unsupported, "is of the unsupported type 1024-bit RSA"},
		{"1024-bit RSA in PKCS #8", pkcs8(t, k.rsa1024), unsupported, "is of the unsupported type 1024-bit RSA"},
		{"1024-bit RSA with a passphrase", openSSHWithPassphrase(t, k.rsa1024), unsupported,
			"is of the unsupported type 1024-bit RSA"},
		{"ECDSA P-224 in SEC 1", sec1(t, k.p224), unsupported, "is of the unsupported type ECDSA P-224"},
		{"ECDSA P-224 in PKCS #8", pkcs8(t, k.p224), unsupported, "is of the unsupported type ECDSA P-224"},
		{"ECDSA secp256k1 in SEC 1", sec1Of(t, oidSecp256k1, outOfRange[:32]), unsupported,
			"is of the unsupported type ECDSA secp256k1"},
		{"ECDSA secp256k1 in PKCS #8", pkcs8Of(t, oidECDSA, oidSecp256k1, ecKey(t, nil, outOfRange)), unsupported,
			"is of the unsupported type ECDSA secp256k1"},
		{"ECDSA brainpoolP384r1 in SEC 1", sec1Of(t, oidBrainpoolP384r1, bytes.Repeat([]byte{1}, 48)), unsupported,
			"is of the unsupported type ECDSA brainpoolP384r1"},
		{"ECDSA on an unknown curve", sec1Of(t, oidUnknown, outOfRange), unsupported,
			"is of the unsupported type ECDSA on the curve 1.2.3.4"},
		// Explicit parameters of other curves, or of an accepted curve but
		// for one parameter, such as a base point of its own
		// (CVE-2020-0601).
		{"ECDSA P-224 in SEC 1 with explicit parameters", sec1Of(t, explicitParams(elliptic.P224()),
			scalar(t, k.p224)), unsupported, otherCurve},
		{"ECDSA P-224 in PKCS #8 with explicit parameters", pkcs8Of(t, oidECDSA, explicitParams(elliptic.P224()),
			ecKey(t, nil, scalar(t, k.p224))), unsupported, otherCurve},
		{"explicit parameters of P-256 but for the base point", sec1Of(t, otherBase, scalar(t, k.p256)), unsupported,
			otherCurve},
		{"explicit parameters of P-256 but for the order", sec1Of(t, otherOrder, scalar(t, k.p256)), unsupported,
			otherCurve},
		{"explicit parameters of P-256 but for the cofactor", sec1Of(t, otherCofactor, scalar(t, k.p256)),
			unsupported, otherCurve},
		{"explicit parameters of P-256 but for the prime", sec1Of(t, otherPrime, scalar(t, k.p256)), unsupported,
			otherCurve},
		{"explicit parameters of P-256 but for a", sec1Of(t, otherA, scalar(t, k.p256)), unsupported, otherCurve},
		{"explicit parameters of P-256 but for b", pkcs8Of(t, oidECDSA, otherB, ecKey(t, nil, scalar(t, k.p256))),
			unsupported, otherCurve},
		{"explicit parameters of a field of characteristic two", sec1Of(t, binaryField, scalar(t, k.p256)),
			unsupported, otherCurve},
		{"X25519", pkcs8(t, k.x25519), unsupported, "is of the unsupported type X25519"},
		{"Ed448", pkcs8Of(t, oidEd448, nil, derOf(t, bytes.Repeat([]byte{1}, 57))), unsupported,
			"is of the unsupported type Ed448"},
		{"ML-DSA-65", pkcs8(t, k.mldsa65), unsupported, "is of the unsupported type ML-DSA-65 (ssh-mldsa-65)"},
		{"RSA-PSS", pkcs8Of(t, oidRSAPSS, nil, derOf(t, struct{ Version int }{})), unsupported,
			"is of the unsupported type RSA-PSS"},
		{"DSA in PKCS #8", pkcs8Of(t, oidDSA, struct{ P, Q, G *big.Int }{big.NewInt(23), big.NewInt(11), big.NewInt(4)},
			derOf(t, big.NewInt(7))), unsupported, "is of the unsupported type DSA"},
		{"DSA in PEM", pemBlock("DSA PRIVATE KEY", garbage), unsupported, "is of the unsupported type DSA"},
		{"DSA in PEM, with a passphrase", pemBlock("DSA PRIVATE KEY", garbage, encrypted...), unsupported,
			"is of the unsupported type DSA"},
		{"DSA in OpenSSH's format", openSSHOf("ssh-dss", "none", garbage), unsupported,
			"is of the unsupported type DSA (ssh-dss)"},
		{"DSA in OpenSSH's format, with a passphrase", openSSHOf("ssh-dss", "aes256-ctr", garbage),
			unsupported, "is of the unsupported type DSA (ssh-dss)"},
		{"an Ed25519 security key", openSSHOf(ssh.KeyAlgoSKED25519, "none", skEd25519PublicKey()), unsupported,
			"is of the unsupported type Ed25519 security key (sk-ssh-ed25519@openssh.com)"},
		{"an Ed25519 security key, with a passphrase", openSSHOf(ssh.KeyAlgoSKED25519, "aes256-ctr",
			skEd25519PublicKey()), unsupported,
			"is of the unsupported type Ed25519 security key (sk-ssh-ed25519@openssh.com)"},
		{"an unknown type in OpenSSH's format", openSSHOf("ssh-unknown@example.com", "none", garbage), unsupported,
			`is of the unsupported type "ssh-unknown@example.com"`},
		{"an unknown algorithm in PKCS #8", pkcs8Of(t, oidUnknown, nil, garbage), unsupported,
			"is of the unsupported type OID 1.2.3.4"},
		// Long names, cut short.
		{"a long unknown type in OpenSSH's format", openSSHOf(strings.Repeat("x", 70)+"@example.com", "none", garbage),
			unsupported, `is of the unsupported type "xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx"`},
		{"a long unknown algorithm in PKCS #8", pkcs8Of(t, oidLong, nil, garbage), unsupported,
			"is of the unsupported type OID 1.2.3.4.5.6.7.8.9.10.11.12.13.14.15.16.17.18.19.20.21.22.23."},
		{"ECDSA on a long unknown curve", sec1Of(t, oidLong, outOfRange), unsupported,
			"is of the unsupported type ECDSA on the curve 1.2.3.4.5.6.7.8.9.10.11.12.13.14.15.16.17.18."},

		// Keys that a passphrase protects, in each format.
		{"Ed25519 with a passphrase", openSSHWithPassphrase(t, k.ed25519), passphrase, "is protected by a passphrase"},
		{"ECDSA P-384 with a passphrase", openSSHWithPassphrase(t, k.p384), passphrase,
			"is protected by a passphrase"},
		{"RSA with a passphrase", openSSHWithPassphrase(t, k.rsa), passphrase, "is protected by a passphrase"},
		{"PKCS #1 with a passphrase", pemBlock("RSA PRIVATE KEY", garbage, encrypted...), passphrase,
			"is protected by a passphrase"},
		{"SEC 1 with a passphrase", pemBlock("EC PRIVATE KEY", garbage, encrypted...), passphrase,
			"is protected by a passphrase"},
		{"PKCS #8 with a passphrase", pemBlock("ENCRYPTED PRIVATE KEY", garbage), passphrase,
			"is protected by a passphrase"},

		// What isn't a private key, or isn't a valid one.
		{"text", []byte("not a key\n"), invalid, "isn't a PEM block, such as the private key file that ssh-keygen writes"},
		{"whitespace", []byte(" \n\t"), invalid,
			"isn't a PEM block, such as the private key file that ssh-keygen writes"},
		{"a public key", ssh.MarshalAuthorizedKey(publicKey(t, k.ed25519)), invalid,
			"is a public key: import the private key, such as ~/.ssh/id_ed25519 rather than ~/.ssh/id_ed25519.pub"},
		{"a PUBLIC KEY block", pemBlock("PUBLIC KEY", garbage), invalid,
			`is a PEM block of the type "PUBLIC KEY", not of a private key`},
		{"a certificate", pemBlock("CERTIFICATE", garbage), invalid,
			`is a PEM block of the type "CERTIFICATE", not of a private key`},
		{"a PEM block of a long type", pemBlock(strings.Repeat("Z", 80), garbage), invalid,
			`is a PEM block of the type "ZZZZZZZZZZZZZZZZZZZZZZZZZZZZZZZZZZZZZZZZZZZZZZZZZZZZZZZZZZZZZZZZ", not of a private key`},
		{"a PGP private key", pemBlock("PGP PRIVATE KEY BLOCK", garbage), invalid,
			"is a private key in a format other than OpenSSH, PKCS #1, PKCS #8 and SEC 1"},
		{"two keys", slices.Concat(ed25519Key, sec1(t, k.p256)), invalid,
			"holds more than one PEM block: import one key at a time"},
		{"OpenSSH's format, corrupt", pemBlock("OPENSSH PRIVATE KEY", garbage), invalid,
			"isn't a valid OpenSSH private key"},
		{"OpenSSH's format, cut short", pemBlock("OPENSSH PRIVATE KEY", der.Bytes[:len(der.Bytes)/2]), invalid,
			"isn't a valid OpenSSH private key"},
		{"PKCS #1, corrupt", pemBlock("RSA PRIVATE KEY", garbage), invalid, "isn't a valid PKCS #1 RSA private key"},
		{"PKCS #8, corrupt", pemBlock("PRIVATE KEY", garbage), invalid, "isn't a valid PKCS #8 private key"},
		{"PKCS #8 RSA, corrupt", pkcs8Of(t, oidRSA, asn1Null{}, garbage), invalid,
			"isn't a valid PKCS #8 private key"},
		{"PKCS #8 Ed25519 of the wrong length", pkcs8Of(t, oidEd25519, nil, derOf(t, garbage[:16])), invalid,
			"isn't a valid PKCS #8 private key"},
		{"PKCS #8 ECDSA P-256 out of range", pkcs8Of(t, oidECDSA, oidP256, ecKey(t, nil, outOfRange)), invalid,
			"isn't a valid PKCS #8 private key"},
		{"SEC 1, corrupt", pemBlock("EC PRIVATE KEY", garbage), invalid, "isn't a valid SEC 1 EC private key"},
		{"SEC 1 ECDSA P-256 out of range", sec1Of(t, oidP256, outOfRange), invalid,
			"isn't a valid SEC 1 EC private key"},
		{"SEC 1 without its curve", sec1Of(t, nil, outOfRange), invalid, "isn't a valid SEC 1 EC private key"},
		{"SEC 1 ECDSA P-256 with explicit parameters, out of range", sec1Of(t, explicitParams(elliptic.P256()),
			outOfRange), invalid, "isn't a valid SEC 1 EC private key"},
		{"PKCS #8 ECDSA P-256 with explicit parameters, out of range", pkcs8Of(t, oidECDSA,
			explicitParams(elliptic.P256()), ecKey(t, nil, outOfRange)), invalid, "isn't a valid PKCS #8 private key"},
		{"PKCS #8 ECDSA P-256 with explicit parameters, corrupt", pkcs8Of(t, oidECDSA, explicitParams(elliptic.P256()),
			garbage), invalid, "isn't a valid PKCS #8 private key"},
		{"SEC 1 with explicit parameters cut short", sec1Of(t, struct{ Version int }{1}, outOfRange), invalid,
			"isn't a valid SEC 1 EC private key"},
		{"SEC 1 with explicit parameters of P-256 and more", sec1Of(t, trailing, scalar(t, k.p256)), invalid,
			"isn't a valid SEC 1 EC private key"},
	}
	for _, tt := range tests {
		nk := sshkeys.NewKey{Name: "key", PrivateKey: secret.New(slices.Clone(tt.in))}
		_, err := s.Create(ctx, p, nk)
		checkError(t, tt.name, err, apperr.Validation, tt.code, "body.private_key: "+tt.message)
		if !bytes.Equal(nk.PrivateKey.Reveal(), tt.in) {
			t.Errorf("%s: Create changed the private key that it was given", tt.name)
		}
		if e, ok := errors.AsType[*apperr.Error](err); ok {
			text := fmt.Sprint(e, e.Details)
			for _, line := range pemLines(tt.in) {
				if strings.Contains(text, string(line)) {
					t.Errorf("%s: the error %s holds the key's %s", tt.name, text, line)
				}
			}
		}
	}
	if list, err := s.List(ctx, p, "", 10); err != nil || len(list) != 0 {
		t.Errorf("the refused imports left the keys %+v, %v", list, err)
	}
	checkEvents(t, w, p)
}

// asn1Null is ASN.1's NULL, the parameters of an RSA key.
type asn1Null struct{}

func TestCreateRefuses(t *testing.T) {
	s, w, _ := newService(t)
	owner, viewer, outsider := w.User(t), w.User(t), w.User(t)
	p := w.Project(t, owner)
	w.Bind(t, p, viewer, rbac.ViewerRole)
	ctx := testworld.As(t.Context(), owner)
	key := openSSH(t, keys().ed25519, "")
	// padded returns key with line breaks after it, n bytes in all.
	padded := func(n int) []byte {
		return append(slices.Clone(key), bytes.Repeat([]byte("\n"), n-len(key))...)
	}

	tests := []struct {
		name      string
		ctx       context.Context
		projectID string
		nk        sshkeys.NewKey
		kind      apperr.Kind
		code      string
		// details are the error's details, as checkError wants them, or
		// nil when they don't matter.
		details []string
	}{
		{"neither", ctx, p, sshkeys.NewKey{Name: "deploy"}, apperr.Validation, "validation_failed",
			[]string{"body: has neither generate: true nor a private_key"}},
		{"an empty private key", ctx, p, sshkeys.NewKey{Name: "deploy", PrivateKey: secret.New([]byte{})},
			apperr.Validation, "validation_failed", []string{"body: has neither generate: true nor a private_key"}},
		{"both", ctx, p, sshkeys.NewKey{Name: "deploy", Generate: true, PrivateKey: secret.New(slices.Clone(key))},
			apperr.Validation, "validation_failed", []string{"body: has both generate: true and a private_key"}},
		{"a private key that's too long", ctx, p,
			sshkeys.NewKey{Name: "deploy", PrivateKey: secret.New(padded(sshkeys.MaxPrivateKeyBytes + 1))},
			apperr.Validation, "validation_failed", []string{"body.private_key: is longer than 16384 bytes"}},
		{"no name", ctx, p, sshkeys.NewKey{Generate: true}, apperr.Validation, "validation_failed",
			[]string{"body.name"}},
		{"a blank name", ctx, p, sshkeys.NewKey{Name: " \t", Generate: true}, apperr.Validation, "validation_failed",
			[]string{"body.name"}},
		{"a long name", ctx, p, sshkeys.NewKey{Name: strings.Repeat("é", projects.MaxNameLength+1), Generate: true},
			apperr.Validation, "validation_failed", []string{"body.name"}},
		{"a name with a line break", ctx, p, sshkeys.NewKey{Name: "de\nploy", Generate: true}, apperr.Validation,
			"validation_failed", []string{"body.name"}},
		{"a long description", ctx, p, sshkeys.NewKey{Name: "deploy", Generate: true,
			Description: strings.Repeat("é", projects.MaxDescriptionLength+1)}, apperr.Validation, "validation_failed",
			[]string{"body.description"}},
		{"a description with a bell", ctx, p, sshkeys.NewKey{Name: "deploy", Generate: true, Description: "ding\a"},
			apperr.Validation, "validation_failed", []string{"body.description"}},
		{"a viewer", testworld.As(t.Context(), viewer), p, sshkeys.NewKey{Name: "deploy", Generate: true},
			apperr.Forbidden, rbac.CodePermissionDenied, nil},
		{"an outsider", testworld.As(t.Context(), outsider), p, sshkeys.NewKey{Name: "deploy", Generate: true},
			apperr.NotFound, "project_not_found", nil},
		{"a project that doesn't exist", ctx, ids.New(), sshkeys.NewKey{Name: "deploy", Generate: true},
			apperr.NotFound, "project_not_found", nil},
		{"anonymous", testworld.Anonymous(t.Context()), p, sshkeys.NewKey{Name: "deploy", Generate: true},
			apperr.Unauthenticated, "unauthenticated", nil},
	}
	for _, tt := range tests {
		_, err := s.Create(tt.ctx, tt.projectID, tt.nk)
		if tt.details == nil {
			checkCode(t, tt.name, err, tt.kind, tt.code)
		} else {
			checkError(t, tt.name, err, tt.kind, tt.code, tt.details...)
		}
	}
	if list, err := s.List(ctx, p, "", 10); err != nil || len(list) != 0 {
		t.Errorf("the refused creations left the keys %+v, %v", list, err)
	}
	checkEvents(t, w, p)

	// The limit of the private key is in bytes. Those of the name and the
	// description are in code points, and whitespace is trimmed before they
	// apply.
	if _, err := s.Create(ctx, p, sshkeys.NewKey{
		Name: "deploy", PrivateKey: secret.New(padded(sshkeys.MaxPrivateKeyBytes)),
	}); err != nil {
		t.Errorf("importing a key of %d bytes: %v", sshkeys.MaxPrivateKeyBytes, err)
	}
	long := strings.Repeat("é", projects.MaxNameLength)
	k, err := s.Create(ctx, p, sshkeys.NewKey{
		Name: " " + long + "\t", Description: strings.Repeat("é", projects.MaxDescriptionLength), Generate: true,
	})
	if err != nil || k.Name != long {
		t.Errorf("Create with the longest name and description = %q, %v", k.Name, err)
	}
}

func TestNames(t *testing.T) {
	s, w, _ := newService(t)
	owner := w.User(t)
	a, b := w.Project(t, owner), w.Project(t, owner)
	ctx := testworld.As(t.Context(), owner)

	deploy := generate(t, s, owner, a, "deploy")
	for _, name := range []string{"deploy", " deploy\t"} {
		_, err := s.Create(ctx, a, sshkeys.NewKey{Name: name, Generate: true})
		checkError(t, fmt.Sprintf("creating a second key called %q", name), err, apperr.Conflict, "ssh_key_name_taken",
			"body.name: is taken")
	}
	// Each project has names of its own.
	generate(t, s, owner, b, "deploy")

	other := generate(t, s, owner, a, "other")
	name := "deploy"
	_, err := s.Update(ctx, a, other.ID, sshkeys.Update{Name: &name})
	checkError(t, "renaming a key to the name of another", err, apperr.Conflict, "ssh_key_name_taken",
		"body.name: is taken")
	// A key may keep its own name.
	if k, err := s.Update(ctx, a, deploy.ID, sshkeys.Update{Name: &name}); err != nil || k != deploy {
		t.Errorf("Update with the key's own name = %+v, %v, want %+v", k, err, deploy)
	}
	// Once its key is deleted, a name is free.
	if err := s.Delete(ctx, a, deploy.ID); err != nil {
		t.Fatal(err)
	}
	if k, err := s.Update(ctx, a, other.ID, sshkeys.Update{Name: &name}); err != nil || k.Name != name {
		t.Errorf("renaming a key to the name of a deleted one = %+v, %v", k, err)
	}
	generate(t, s, owner, a, "other")
}

func TestUpdate(t *testing.T) {
	s, w, c := newService(t)
	owner, maintainer, viewer := w.User(t), w.User(t), w.User(t)
	p := w.Project(t, owner)
	w.Bind(t, p, maintainer, rbac.MaintainerRole)
	w.Bind(t, p, viewer, rbac.ViewerRole)
	created := generate(t, s, owner, p, "deploy")
	asMaintainer := testworld.As(t.Context(), maintainer)
	ptr := func(s string) *string { return &s }

	want := created
	events := []event{{audit.SSHKeyCreated, owner.ID, created.ID, createdDetails(created, true)}}
	for _, step := range []struct {
		upd               sshkeys.Update
		name, description string
		// fields are the JSON of the fields that change, as the event
		// gives them, or "" when none do.
		fields string
	}{
		{sshkeys.Update{Name: ptr(" deploy-2 ")}, "deploy-2", "", `["name"]`},
		{sshkeys.Update{Description: ptr("Signs in to **CI**.")}, "deploy-2", "Signs in to **CI**.", `["description"]`},
		{sshkeys.Update{Name: ptr("deploy"), Description: ptr("Deploys.")}, "deploy", "Deploys.",
			`["name", "description"]`},
		// An update that changes nothing writes nothing.
		{sshkeys.Update{Name: ptr("\tdeploy "), Description: ptr("Deploys.")}, "deploy", "Deploys.", ""},
		{sshkeys.Update{}, "deploy", "Deploys.", ""},
		{sshkeys.Update{Description: ptr("")}, "deploy", "", `["description"]`},
	} {
		c.now = c.now.Add(time.Hour)
		got, err := s.Update(asMaintainer, p, created.ID, step.upd)
		want.Name, want.Description = step.name, step.description
		if step.fields != "" {
			want.UpdatedAt, want.UpdatedBy = c.now, maintainer.ID
			events = append([]event{{audit.SSHKeyUpdated, maintainer.ID, created.ID, `{"fields": ` + step.fields + `}`}},
				events...)
		}
		if err != nil || got != want {
			t.Errorf("Update(%+v) = %+v, %v, want %+v", step.upd, got, err, want)
		}
		if got, err := s.Get(asMaintainer, p, created.ID); err != nil || got != want {
			t.Errorf("Get after Update(%+v) = %+v, %v, want %+v", step.upd, got, err, want)
		}
	}
	// The key material never changes.
	pub, _, _, _, err := ssh.ParseAuthorizedKey([]byte(created.PublicKey))
	if err != nil {
		t.Fatal(err)
	}
	checkPrivateKey(t, s, want, pub)

	ctx := testworld.As(t.Context(), owner)
	_, err = s.Update(ctx, p, created.ID, sshkeys.Update{Name: ptr(" ")})
	checkError(t, "a blank name", err, apperr.Validation, "validation_failed", "body.name")
	_, err = s.Update(ctx, p, created.ID,
		sshkeys.Update{Description: ptr(strings.Repeat("é", projects.MaxDescriptionLength+1))})
	checkError(t, "a long description", err, apperr.Validation, "validation_failed", "body.description")
	_, err = s.Update(ctx, p, ids.New(), sshkeys.Update{Name: ptr("other")})
	checkError(t, "a key that doesn't exist", err, apperr.NotFound, "ssh_key_not_found")
	_, err = s.Update(testworld.As(t.Context(), viewer), p, created.ID, sshkeys.Update{Name: ptr("other")})
	checkCode(t, "a viewer", err, apperr.Forbidden, rbac.CodePermissionDenied)
	checkEvents(t, w, p, events...)
}

func TestDelete(t *testing.T) {
	s, w, _ := newService(t)
	owner, viewer := w.User(t), w.User(t)
	p := w.Project(t, owner)
	w.Bind(t, p, viewer, rbac.ViewerRole)
	ctx := testworld.As(t.Context(), owner)
	deploy := generate(t, s, owner, p, "deploy")
	backup := generate(t, s, owner, p, "backup")

	err := s.Delete(testworld.As(t.Context(), viewer), p, deploy.ID)
	checkCode(t, "a viewer deleting a key", err, apperr.Forbidden, rbac.CodePermissionDenied)
	if err := s.Delete(ctx, p, deploy.ID); err != nil {
		t.Fatal(err)
	}
	_, err = s.Get(ctx, p, deploy.ID)
	checkError(t, "getting the deleted key", err, apperr.NotFound, "ssh_key_not_found")
	_, err = s.PrivateKey(t.Context(), p, deploy.ID)
	checkError(t, "the private key of the deleted key", err, apperr.NotFound, "ssh_key_not_found")
	err = s.Delete(ctx, p, deploy.ID)
	checkError(t, "deleting the deleted key", err, apperr.NotFound, "ssh_key_not_found")
	if list, err := s.List(ctx, p, "", 10); err != nil || !slices.Equal(list, []sshkeys.Key{backup}) {
		t.Errorf("List = %+v, %v, want the backup key alone", list, err)
	}
	checkEvents(t, w, p,
		event{audit.SSHKeyDeleted, owner.ID, deploy.ID, fmt.Sprintf(`{"name": "deploy", "fingerprint": %q}`, deploy.Fingerprint)},
		event{audit.SSHKeyCreated, owner.ID, backup.ID, createdDetails(backup, true)},
		event{audit.SSHKeyCreated, owner.ID, deploy.ID, createdDetails(deploy, true)},
	)

	// Deleting the project deletes its keys.
	ps := projects.New(w.DB, w.RBAC, w.Keyring, w.Audit)
	project, err := ps.Get(ctx, p)
	if err != nil {
		t.Fatal(err)
	}
	if err := ps.Delete(ctx, p, project.Name); err != nil {
		t.Fatal(err)
	}
	if rows, err := w.DB.Read().ListSSHKeyPrivateKeys(t.Context(), p); err != nil || len(rows) != 0 {
		t.Errorf("the deleted project has %d keys, %v", len(rows), err)
	}
}

// A key that servers use can't be deleted: the error lists them, in the
// order of their names.
func TestDeleteInUse(t *testing.T) {
	s, w, _ := newService(t)
	owner := w.User(t)
	p := w.Project(t, owner)
	ctx := testworld.As(t.Context(), owner)
	ss := servers.New(w.DB, w.RBAC, s, w.Audit)
	publicKey := func(k sshkeys.Key) ssh.PublicKey {
		pub, _, _, _, err := ssh.ParseAuthorizedKey([]byte(k.PublicKey))
		if err != nil {
			t.Fatal(err)
		}
		return pub
	}
	deploy := generate(t, s, owner, p, "deploy")
	hosts := map[string]*sshtest.Server{}
	create := func(name string) servers.Server {
		h := sshtest.Start(t)
		h.Authorize("root", publicKey(deploy))
		hosts[name] = h
		srv, err := ss.Create(ctx, p, servers.NewServer{Name: name, Connection: servers.Connection{
			Address: h.Address(), Port: h.Port(), SSHUser: "root", SSHKeyID: deploy.ID,
		}})
		if err != nil {
			t.Fatalf("creating the server %s: %v", name, err)
		}
		return srv
	}
	web, db := create("web"), create("db")
	checkMessage := func(what string, err error, message string) {
		t.Helper()
		if e, ok := errors.AsType[*apperr.Error](err); !ok || e.Message != message {
			t.Errorf("%s: %v, want the message %q", what, err, message)
		}
	}

	err := s.Delete(ctx, p, deploy.ID)
	checkError(t, "deleting the key of web and db", err, apperr.Conflict, sshkeys.CodeInUse,
		"servers[0].id: "+db.ID, "servers[0].name: db", "servers[1].id: "+web.ID, "servers[1].name: web")
	checkMessage("deleting the key of web and db", err,
		"the SSH key is used by 2 servers, which the details list: give them another SSH key, or delete them, first")
	if err := ss.Delete(ctx, p, db.ID); err != nil {
		t.Fatal(err)
	}
	err = s.Delete(ctx, p, deploy.ID)
	checkError(t, "deleting the key of web", err, apperr.Conflict, sshkeys.CodeInUse,
		"servers[0].id: "+web.ID, "servers[0].name: web")
	checkMessage("deleting the key of web", err,
		"the SSH key is used by 1 server, which the details list: give them another SSH key, or delete them, first")
	if _, err := s.Get(ctx, p, deploy.ID); err != nil {
		t.Errorf("getting the key in use: %v", err)
	}

	// Once web has another key, deploy can go.
	backup := generate(t, s, owner, p, "backup")
	hosts["web"].Authorize("root", publicKey(backup))
	if _, err := ss.Update(ctx, p, web.ID, servers.Update{SSHKeyID: &backup.ID}); err != nil {
		t.Fatal(err)
	}
	if err := s.Delete(ctx, p, deploy.ID); err != nil {
		t.Errorf("deleting the key that no server uses: %v", err)
	}
	checkEvents(t, w, p,
		event{audit.SSHKeyDeleted, owner.ID, deploy.ID, fmt.Sprintf(`{"name": "deploy", "fingerprint": %q}`, deploy.Fingerprint)},
		event{audit.SSHKeyCreated, owner.ID, backup.ID, createdDetails(backup, true)},
		event{audit.SSHKeyCreated, owner.ID, deploy.ID, createdDetails(deploy, true)},
	)
}

// A project's keys are its own: under another project, they don't exist.
func TestVisibility(t *testing.T) {
	s, w, _ := newService(t)
	alice, bob := w.User(t), w.User(t)
	a, b := w.Project(t, alice), w.Project(t, bob)
	ka := generate(t, s, alice, a, "deploy")
	kb := generate(t, s, bob, b, "deploy")
	asAlice := testworld.As(t.Context(), alice)
	name := "stolen"

	for _, id := range []string{kb.ID, ids.New(), "not-an-id"} {
		_, err := s.Get(asAlice, a, id)
		checkError(t, "Get("+id+")", err, apperr.NotFound, "ssh_key_not_found")
		_, err = s.Update(asAlice, a, id, sshkeys.Update{Name: &name})
		checkError(t, "Update("+id+")", err, apperr.NotFound, "ssh_key_not_found")
		err = s.Delete(asAlice, a, id)
		checkError(t, "Delete("+id+")", err, apperr.NotFound, "ssh_key_not_found")
		_, err = s.PrivateKey(t.Context(), a, id)
		checkError(t, "PrivateKey("+id+")", err, apperr.NotFound, "ssh_key_not_found")
		_, err = s.Signer(t.Context(), a, id)
		checkError(t, "Signer("+id+")", err, apperr.NotFound, "ssh_key_not_found")
	}
	_, err := s.Get(asAlice, b, kb.ID)
	checkCode(t, "Alice getting a key of Bob's project", err, apperr.NotFound, "project_not_found")
	_, err = s.List(asAlice, b, "", 10)
	checkCode(t, "Alice listing the keys of Bob's project", err, apperr.NotFound, "project_not_found")

	if got, err := s.Get(testworld.As(t.Context(), bob), b, kb.ID); err != nil || got != kb {
		t.Errorf("Bob's key is %+v, %v, want %+v", got, err, kb)
	}
	if list, err := s.List(asAlice, a, "", 10); err != nil || !slices.Equal(list, []sshkeys.Key{ka}) {
		t.Errorf("List = %+v, %v, want Alice's key alone", list, err)
	}
}

func TestList(t *testing.T) {
	s, w, _ := newService(t)
	owner, viewer := w.User(t), w.User(t)
	a, b := w.Project(t, owner), w.Project(t, owner)
	w.Bind(t, a, viewer, rbac.ViewerRole)
	var all []sshkeys.Key
	for i := range 5 {
		all = append(all, generate(t, s, owner, a, fmt.Sprintf("key %d", i)))
	}
	generate(t, s, owner, b, "elsewhere")
	slices.SortFunc(all, func(x, y sshkeys.Key) int { return strings.Compare(x.ID, y.ID) })

	// A viewer reads the keys, a page at a time.
	asViewer := testworld.As(t.Context(), viewer)
	var got []sshkeys.Key
	for after := ""; ; {
		page, err := s.List(asViewer, a, after, 2)
		if err != nil {
			t.Fatal(err)
		}
		got = append(got, page...)
		if len(page) < 2 {
			break
		}
		after = page[len(page)-1].ID
	}
	if !slices.Equal(got, all) {
		t.Errorf("the pages hold %+v, want %+v", got, all)
	}
	if k, err := s.Get(asViewer, a, all[0].ID); err != nil || k != all[0] {
		t.Errorf("the viewer: Get = %+v, %v, want %+v", k, err, all[0])
	}
	_, err := s.List(asViewer, b, "", 10)
	checkCode(t, "the viewer listing another project's keys", err, apperr.NotFound, "project_not_found")
}

func TestProjectPrivateKeys(t *testing.T) {
	s, w, _ := newService(t)
	owner := w.User(t)
	a, b, empty := w.Project(t, owner), w.Project(t, owner), w.Project(t, owner)
	ctx := testworld.As(t.Context(), owner)
	k := keys()
	want := []sshkeys.Key{generate(t, s, owner, a, "generated")}
	for name, in := range map[string][]byte{"rsa": pkcs1(k.rsa), "p384": sec1(t, k.p384)} {
		key, err := s.Create(ctx, a, sshkeys.NewKey{Name: name, PrivateKey: secret.New(in)})
		if err != nil {
			t.Fatal(err)
		}
		want = append(want, key)
	}
	generate(t, s, owner, b, "elsewhere")
	slices.SortFunc(want, func(x, y sshkeys.Key) int { return strings.Compare(x.ID, y.ID) })

	// It checks no permission: the context carries no principal.
	got, err := s.ProjectPrivateKeys(t.Context(), a)
	if err != nil || len(got) != len(want) {
		t.Fatalf("ProjectPrivateKeys = %d keys, %v, want %d", len(got), err, len(want))
	}
	for i, pk := range got {
		signer, err := ssh.ParsePrivateKey(pk.Reveal())
		if err != nil || authorizedKey(signer.PublicKey())+" mylab:"+want[i].ID != want[i].PublicKey {
			t.Errorf("private key %d: %v; want the private key of %s", i, err, want[i].PublicKey)
		}
		pk.Wipe()
	}
	if got, err := s.ProjectPrivateKeys(t.Context(), empty); err != nil || len(got) != 0 {
		t.Errorf("the private keys of a project without keys: %d, %v", len(got), err)
	}
}

// The database never holds a private key in the clear, as PEM or as the
// numbers that it encodes. Each is sealed for its own row, where alone it
// opens.
func TestPrivateKeysSealed(t *testing.T) {
	s, w, _ := newService(t)
	owner := w.User(t)
	a, b := w.Project(t, owner), w.Project(t, owner)
	ctx := testworld.As(t.Context(), owner)
	k := keys()
	p256, err := k.p256.Bytes()
	if err != nil {
		t.Fatal(err)
	}
	// The secrets, besides the lines of the PEM of each key, as imported
	// and as stored.
	secrets := [][]byte{
		k.ed25519.Seed(), p256, k.rsa.D.Bytes(), k.rsa.Primes[0].Bytes(), k.rsa.Primes[1].Bytes(),
		[]byte("PRIVATE KEY"), []byte("openssh-key-v1"),
	}
	// addLines adds the lines of in, the PEM of the private key of key, to
	// the secrets, but for those that its public key holds too: a private
	// key holds its public key, which the database holds as public_key,
	// and a line of the one can be a line of the other.
	addLines := func(key sshkeys.Key, in []byte) {
		t.Helper()
		n := 0
		for _, line := range pemLines(in) {
			if !strings.Contains(key.PublicKey, string(line)) {
				secrets = append(secrets, line)
				n++
			}
		}
		if n == 0 {
			t.Fatalf("the PEM of the private key of %s has no line that its public key doesn't hold", key.Name)
		}
	}
	var created []sshkeys.Key
	for name, in := range map[string][]byte{
		"ed25519": openSSH(t, k.ed25519, "laptop"),
		"p256":    sec1(t, k.p256),
		"rsa":     pkcs1(k.rsa),
	} {
		key, err := s.Create(ctx, a, sshkeys.NewKey{Name: name, PrivateKey: secret.New(slices.Clone(in))})
		if err != nil {
			t.Fatal(err)
		}
		created = append(created, key)
		addLines(key, in)
	}
	created = append(created, generate(t, s, owner, a, "generated"), generate(t, s, owner, b, "elsewhere"))
	for _, key := range created {
		pk, err := s.PrivateKey(t.Context(), key.ProjectID, key.ID)
		if err != nil {
			t.Fatal(err)
		}
		addLines(key, pk.Reveal())
		raw, err := ssh.ParseRawPrivateKey(pk.Reveal())
		if err != nil {
			t.Fatal(err)
		}
		if ed, ok := raw.(*ed25519.PrivateKey); ok {
			secrets = append(secrets, ed.Seed())
		}
		pk.Wipe()
	}
	files := databaseFiles(t, w)
	for _, s := range secrets {
		// Zeros, as of a wiped secret, are in any file.
		if len(bytes.Trim(s, "\x00")) == 0 {
			t.Fatalf("a secret to look for is %d zero bytes", len(s))
		}
		if bytes.Contains(files, s) {
			t.Errorf("the database's files hold %q", s)
		}
	}

	// A sealed private key moved to another row, of its project or of
	// another, doesn't open there.
	read := func(projectID, id string) queries.SSHKey {
		t.Helper()
		row, err := w.DB.Read().GetSSHKey(t.Context(), queries.GetSSHKeyParams{ProjectID: projectID, ID: id})
		if err != nil {
			t.Fatal(err)
		}
		return row
	}
	for _, from := range []sshkeys.Key{created[0], created[len(created)-1]} {
		row := read(from.ProjectID, from.ID)
		id := ids.New()
		err := w.DB.WriteTx(t.Context(), func(ctx context.Context, q *queries.Queries) error {
			_, err := q.CreateSSHKey(ctx, queries.CreateSSHKeyParams{
				ID: id, ProjectID: a, Name: "moved " + id, KeyType: row.KeyType, PublicKey: row.PublicKey,
				Fingerprint: row.Fingerprint, PrivateKey: row.PrivateKey, CreatedAt: row.CreatedAt,
				CreatedBy: row.CreatedBy, UpdatedAt: row.UpdatedAt, UpdatedBy: row.UpdatedBy,
			})
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		if pk, err := s.PrivateKey(t.Context(), a, id); err == nil || pk.Reveal() != nil {
			t.Errorf("the private key of %s opened in another row of project %s: %v", from.Name, a, err)
		}
	}
}
