package sshkeys

import (
	"bytes"
	"crypto"
	"crypto/ecdh"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/asn1"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"strings"

	"golang.org/x/crypto/ssh"

	"github.com/analitika-tech/myLab/internal/master/apperr"
	"github.com/analitika-tech/myLab/internal/platform/secret"
)

// The types of the keys that the master accepts, as SSH names them: a key's
// Type.
const (
	TypeEd25519   = ssh.KeyAlgoED25519
	TypeECDSAP256 = ssh.KeyAlgoECDSA256
	TypeECDSAP384 = ssh.KeyAlgoECDSA384
	TypeECDSAP521 = ssh.KeyAlgoECDSA521
	TypeRSA       = ssh.KeyAlgoRSA
)

// The limits of an imported private key.
const (
	// MaxPrivateKeyBytes is the size of the largest private key that the
	// master imports, in bytes of PEM.
	MaxPrivateKeyBytes = 16 << 10
	// MinRSABits is the size of the smallest RSA key that the master
	// accepts.
	MinRSABits = 2048
)

// ErrPassphraseProtected is a private key that a passphrase protects. The
// master uses its keys unattended, with no one to ask for the passphrase.
var ErrPassphraseProtected = apperr.New(apperr.Validation, "ssh_key_passphrase_protected",
	"the private key is protected by a passphrase, which the master would have no one to ask for when it uses the "+
		"key: remove the passphrase from a copy of the key, as with ssh-keygen -p, and import that").
	WithDetails(apperr.Detail{Location: "body.private_key", Message: "is protected by a passphrase"})

// The errors about private keys tell nothing of what the request sent but
// the types of the key and of its PEM block, which are public.

// unsupported returns the ssh_key_unsupported error about a key of the type
// kind, such as DSA or 1024-bit RSA.
func unsupported(kind string) error {
	return apperr.New(apperr.Validation, "ssh_key_unsupported",
		fmt.Sprintf("the key's type, %s, isn't supported: import an Ed25519 key, an ECDSA key on P-256, P-384 or "+
			"P-521, or an RSA key of at least 2048 bits", kind)).
		WithDetails(apperr.Detail{Location: "body.private_key", Message: "is of the unsupported type " + kind})
}

// invalidKey returns the ssh_key_invalid error about a private key that the
// master can't read, for the reason problem.
func invalidKey(problem string) error {
	return apperr.New(apperr.Validation, "ssh_key_invalid",
		"the private key isn't a PEM block of a private key in the OpenSSH, PKCS #1, PKCS #8 or SEC 1 format").
		WithDetails(apperr.Detail{Location: "body.private_key", Message: problem})
}

// material is a private key that the master accepts, as it stores it.
type material struct {
	// privateKey is the private key in OpenSSH's format, as PEM: what the
	// master seals. Whoever holds the material wipes it.
	privateKey secret.Value
	// keyType is the key's SSH type, one of the Type constants.
	keyType string
	// publicKey is the public key as one authorized_keys line, with the
	// key's comment.
	publicKey string
	// fingerprint is the SHA-256 fingerprint of the public key, as
	// ssh-keygen -l prints it.
	fingerprint string
}

// generateKey returns the material of a new Ed25519 key, from crypto/rand,
// whose comment is comment.
func generateKey(comment string) (material, error) {
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return material{}, fmt.Errorf("sshkeys: generate a key: %w", err)
	}
	defer clear(key)
	return materialOf(key, comment)
}

// importKey returns the material of the private key that in holds, as
// parsePrivateKey reads it, whose comment becomes comment. It doesn't keep
// in.
func importKey(in []byte, comment string) (material, error) {
	key, err := parsePrivateKey(in)
	if err != nil {
		return material{}, err
	}
	// An Ed25519 key is bytes, which can be wiped. The big numbers of the
	// others can't.
	if k, ok := key.(ed25519.PrivateKey); ok {
		defer clear(k)
	}
	return materialOf(key, comment)
}

// materialOf returns the material of key, which parsePrivateKey accepts,
// with the comment.
func materialOf(key crypto.PrivateKey, comment string) (material, error) {
	signer, err := ssh.NewSignerFromKey(key)
	if err != nil {
		return material{}, fmt.Errorf("sshkeys: read the public key: %w", err)
	}
	// The conversion to OpenSSH's format, which OpenSSH, and so Ansible,
	// always reads.
	block, err := ssh.MarshalPrivateKey(key, comment)
	if err != nil {
		return material{}, fmt.Errorf("sshkeys: convert the key to OpenSSH's format: %w", err)
	}
	defer clear(block.Bytes)
	pub := signer.PublicKey()
	return material{
		privateKey:  secret.New(pem.EncodeToMemory(block)),
		keyType:     pub.Type(),
		publicKey:   strings.TrimSuffix(string(ssh.MarshalAuthorizedKey(pub)), "\n") + " " + comment,
		fingerprint: ssh.FingerprintSHA256(pub),
	}, nil
}

// parsePrivateKey returns the private key that in holds: one PEM block of a
// private key in the OpenSSH, PKCS #1, PKCS #8 or SEC 1 format, without a
// passphrase. Text around the block is ignored, as are blocks of
// parameters, such as the EC PARAMETERS block that openssl ecparam writes
// before the key. The key is of a type that the master accepts: an
// ed25519.PrivateKey, an *ecdsa.PrivateKey on P-256, P-384 or P-521, whose
// curve an EC key names or gives by its explicit parameters, or an
// *rsa.PrivateKey of at least MinRSABits.
//
// A key of another type is ssh_key_unsupported, which names the type, a
// key protected by a passphrase is ErrPassphraseProtected, and anything
// else that isn't such a key is ssh_key_invalid. It doesn't keep in, and
// it wipes the DER that it decodes from it.
func parsePrivateKey(in []byte) (crypto.PrivateKey, error) {
	block, err := keyBlock(in)
	if err != nil {
		return nil, err
	}
	defer clear(block.Bytes)
	if block.Type == "DSA PRIVATE KEY" {
		return nil, unsupported("DSA")
	}
	if block.Type == "ENCRYPTED PRIVATE KEY" || strings.Contains(block.Headers["Proc-Type"], "ENCRYPTED") {
		return nil, ErrPassphraseProtected
	}
	var key any
	switch block.Type {
	case "OPENSSH PRIVATE KEY":
		return parseOpenSSH(block.Bytes)
	case "RSA PRIVATE KEY":
		if key, err = x509.ParsePKCS1PrivateKey(block.Bytes); err != nil {
			return nil, invalidKey("isn't a valid PKCS #1 RSA private key")
		}
	case "PRIVATE KEY":
		key, err = parsePKCS8(block.Bytes)
	case "EC PRIVATE KEY":
		key, err = parseSEC1(block.Bytes)
	default:
		if strings.Contains(block.Type, "PRIVATE") {
			return nil, invalidKey("is a private key in a format other than OpenSSH, PKCS #1, PKCS #8 and SEC 1")
		}
		// Such as PUBLIC KEY or CERTIFICATE.
		return nil, invalidKey(fmt.Sprintf("is a PEM block of the type %.64q, not of a private key", block.Type))
	}
	if err != nil {
		return nil, err
	}
	return checkKey(key)
}

// keyBlock returns the one PEM block of in that isn't a block of
// parameters. When it fails, it wipes what it decoded.
func keyBlock(in []byte) (*pem.Block, error) {
	var key *pem.Block
	for rest := in; ; {
		var b *pem.Block
		if b, rest = pem.Decode(rest); b == nil {
			break
		}
		// Parameters, such as EC PARAMETERS and DSA PARAMETERS, are
		// public.
		if strings.HasSuffix(b.Type, " PARAMETERS") {
			continue
		}
		if key != nil {
			clear(key.Bytes)
			clear(b.Bytes)
			return nil, invalidKey("holds more than one PEM block: import one key at a time")
		}
		key = b
	}
	if key == nil {
		if _, _, _, _, err := ssh.ParseAuthorizedKey(in); err == nil {
			return nil, invalidKey("is a public key: import the private key, such as ~/.ssh/id_ed25519 rather than " +
				"~/.ssh/id_ed25519.pub")
		}
		return nil, invalidKey("isn't a PEM block, such as the private key file that ssh-keygen writes")
	}
	return key, nil
}

// parseOpenSSH returns the private key of der, the content of an OPENSSH
// PRIVATE KEY block, as parsePrivateKey does.
func parseOpenSSH(der []byte) (crypto.PrivateKey, error) {
	// x/crypto reads OpenSSH keys from PEM only.
	encoded := pem.EncodeToMemory(&pem.Block{Type: "OPENSSH PRIVATE KEY", Bytes: der})
	defer clear(encoded)
	key, err := ssh.ParseRawPrivateKey(encoded)
	if missing, ok := errors.AsType[*ssh.PassphraseMissingError](err); ok {
		// The public key is in the clear: a key of a type that the master
		// doesn't accept is unsupported, with a passphrase or without.
		if err := checkPublicKey(missing.PublicKey); err != nil {
			return nil, err
		}
		return nil, ErrPassphraseProtected
	}
	if err != nil {
		// x/crypto doesn't read every type, nor every public key.
		if t, ok := openSSHKeyType(der); ok && !acceptedTypes[t] {
			return nil, unsupported(typeName(t))
		}
		return nil, invalidKey("isn't a valid OpenSSH private key")
	}
	return checkKey(key)
}

// acceptedTypes are the types of the keys that the master accepts.
var acceptedTypes = map[string]bool{
	TypeEd25519: true, TypeECDSAP256: true, TypeECDSAP384: true, TypeECDSAP521: true, TypeRSA: true,
}

// checkKey returns key, which a parser returned, as parsePrivateKey does, or
// the ssh_key_unsupported error that names its type.
func checkKey(key any) (crypto.PrivateKey, error) {
	switch k := key.(type) {
	case ed25519.PrivateKey:
		return k, nil
	case *ed25519.PrivateKey:
		// What x/crypto returns for an OpenSSH key.
		return *k, nil
	case *ecdsa.PrivateKey:
		switch k.Curve {
		case elliptic.P256(), elliptic.P384(), elliptic.P521():
			return k, nil
		}
		return nil, unsupported("ECDSA " + k.Curve.Params().Name)
	case *rsa.PrivateKey:
		if bits := k.N.BitLen(); bits < MinRSABits {
			return nil, unsupported(fmt.Sprintf("%d-bit RSA", bits))
		}
		return k, nil
	case *ecdh.PrivateKey:
		// x509 returns one for an X25519 key only.
		if k.Curve() == ecdh.X25519() {
			return nil, unsupported("X25519")
		}
		return nil, unsupported("ECDH")
	}
	// Name the others by their SSH types, when x/crypto knows them, such as
	// ssh-mldsa-65.
	if signer, err := ssh.NewSignerFromKey(key); err == nil {
		return nil, unsupported(typeName(signer.PublicKey().Type()))
	}
	return nil, unsupported(fmt.Sprintf("%T", key))
}

// checkPublicKey returns nil when pub is the public key of a key of a type
// that the master accepts, and otherwise the ssh_key_unsupported error that
// names its type.
func checkPublicKey(pub ssh.PublicKey) error {
	if !acceptedTypes[pub.Type()] {
		return unsupported(typeName(pub.Type()))
	}
	if c, ok := pub.(ssh.CryptoPublicKey); ok {
		if k, ok := c.CryptoPublicKey().(*rsa.PublicKey); ok && k.N.BitLen() < MinRSABits {
			return unsupported(fmt.Sprintf("%d-bit RSA", k.N.BitLen()))
		}
	}
	return nil
}

// typeNames are the names of the SSH key types, as the errors give them.
var typeNames = map[string]string{
	ssh.KeyAlgoED25519:    "Ed25519",
	ssh.KeyAlgoECDSA256:   "ECDSA P-256",
	ssh.KeyAlgoECDSA384:   "ECDSA P-384",
	ssh.KeyAlgoECDSA521:   "ECDSA P-521",
	ssh.KeyAlgoRSA:        "RSA",
	"ssh-dss":             "DSA", // ssh.InsecureKeyAlgoDSA, which golang.org/x/crypto/ssh deprecates.
	ssh.KeyAlgoSKED25519:  "Ed25519 security key",
	ssh.KeyAlgoSKECDSA256: "ECDSA P-256 security key",
	ssh.KeyAlgoMLDSA44:    "ML-DSA-44",
	ssh.KeyAlgoMLDSA65:    "ML-DSA-65",
	ssh.KeyAlgoMLDSA87:    "ML-DSA-87",
}

// typeName returns the name of the SSH key type t, for an error: its name
// with t, such as "DSA (ssh-dss)", or t, quoted, for a type without a name.
func typeName(t string) string {
	if name, ok := typeNames[t]; ok {
		return name + " (" + t + ")"
	}
	return fmt.Sprintf("%.64q", t)
}

// openSSHKeyType returns the type of the key in der, the content of an
// OPENSSH PRIVATE KEY block, which its envelope holds in the clear
// (OpenSSH's PROTOCOL.key): the first field of the key's public key. It's
// false when der isn't the envelope of one key.
func openSSHKeyType(der []byte) (string, bool) {
	rest, ok := bytes.CutPrefix(der, []byte("openssh-key-v1\x00"))
	if !ok {
		return "", false
	}
	// ssh.Unmarshal reads byte fields in place: it copies nothing secret.
	var envelope struct {
		CipherName   string
		KdfName      string
		KdfOpts      string
		NumKeys      uint32
		PubKey       []byte
		PrivKeyBlock []byte
	}
	if err := ssh.Unmarshal(rest, &envelope); err != nil || envelope.NumKeys != 1 {
		return "", false
	}
	var pub struct {
		Type string
		Rest []byte `ssh:"rest"`
	}
	if err := ssh.Unmarshal(envelope.PubKey, &pub); err != nil {
		return "", false
	}
	return pub.Type, true
}

// The names of the algorithms of PKCS #8 private keys, and of the curves
// of EC keys, by their OIDs.
var (
	pkcs8Algorithms = map[string]string{
		"1.2.840.113549.1.1.1":    "RSA",
		"1.2.840.113549.1.1.10":   "RSA-PSS",
		"1.2.840.10040.4.1":       "DSA",
		"1.2.840.10045.2.1":       "ECDSA",
		"1.3.101.110":             "X25519",
		"1.3.101.111":             "X448",
		"1.3.101.112":             "Ed25519",
		"1.3.101.113":             "Ed448",
		"2.16.840.1.101.3.4.3.17": "ML-DSA-44",
		"2.16.840.1.101.3.4.3.18": "ML-DSA-65",
		"2.16.840.1.101.3.4.3.19": "ML-DSA-87",
	}
	curves = map[string]string{
		"1.3.132.0.33":          "P-224",
		"1.2.840.10045.3.1.7":   "P-256",
		"1.3.132.0.34":          "P-384",
		"1.3.132.0.35":          "P-521",
		"1.3.132.0.10":          "secp256k1",
		"1.3.36.3.3.2.8.1.1.7":  "brainpoolP256r1",
		"1.3.36.3.3.2.8.1.1.11": "brainpoolP384r1",
		"1.3.36.3.3.2.8.1.1.13": "brainpoolP512r1",
	}
)

// parsePKCS8 returns the private key of der, the content of a PRIVATE KEY
// block (PKCS #8, RFC 5208), as x509 parses it, or as parseEC does an EC
// key that x509 can't parse. Otherwise, the error is ssh_key_unsupported,
// which names the key's algorithm, unless that's one that the master
// accepts, of which der isn't a valid key: ssh_key_invalid.
func parsePKCS8(der []byte) (any, error) {
	if key, err := x509.ParsePKCS8PrivateKey(der); err == nil {
		return key, nil
	}
	const problem = "isn't a valid PKCS #8 private key"
	// asn1 reads the key itself, an OCTET STRING, into a RawValue in
	// place: it copies nothing secret. It ignores what follows the key.
	var k struct {
		Version    int
		Algo       pkix.AlgorithmIdentifier
		PrivateKey asn1.RawValue `asn1:"optional"`
	}
	if _, err := asn1.Unmarshal(der, &k); err != nil {
		return nil, invalidKey(problem)
	}
	switch name, ok := pkcs8Algorithms[k.Algo.Algorithm.String()]; {
	case !ok:
		return nil, unsupported(fmt.Sprintf("%.64s", "OID "+k.Algo.Algorithm.String()))
	case name == "RSA" || name == "Ed25519":
		return nil, invalidKey(problem)
	case name == "ECDSA":
		// The key is an EC private key (SEC 1), whose ECParameters are
		// the algorithm's.
		return parseEC(k.Algo.Parameters.FullBytes, k.PrivateKey.Bytes, problem)
	default:
		return nil, unsupported(name)
	}
}

// parseSEC1 returns the private key of der, the content of an EC PRIVATE KEY
// block (SEC 1, RFC 5915), as parsePKCS8 does.
func parseSEC1(der []byte) (any, error) {
	if key, err := x509.ParseECPrivateKey(der); err == nil {
		return key, nil
	}
	var k struct {
		Version    int
		PrivateKey asn1.RawValue
		// Params is the [0] that holds the key's ECParameters.
		Params asn1.RawValue `asn1:"optional,explicit,tag:0"`
	}
	if _, err := asn1.Unmarshal(der, &k); err != nil {
		return nil, invalidKey("isn't a valid SEC 1 EC private key")
	}
	return parseEC(k.Params.Bytes, der, "isn't a valid SEC 1 EC private key")
}

// parseEC returns the private key of der, an EC private key (SEC 1, RFC
// 5915) that x509 can't parse, whose ECParameters (RFC 5480) are params,
// when they're the explicit parameters of a curve that the master accepts.
// The ssh-keygen of macOS, which uses LibreSSL, writes ECDSA keys so with
// -m PEM and -m PKCS8; x509 parses those that name their curve alone.
// Explicit parameters of another curve are ssh_key_unsupported, and other
// parameters paramsError's, for the reason problem.
func parseEC(params, der []byte, problem string) (any, error) {
	curve, explicit := explicitCurve(params)
	switch {
	case !explicit:
		return nil, paramsError(params, problem)
	case curve == nil:
		return nil, unsupported("ECDSA with explicit parameters of a curve other than P-256, P-384 and P-521")
	}
	// asn1 reads the key itself into a RawValue in place, and ignores
	// what follows it: the parameters and the public key, which x509
	// computes.
	var k struct {
		Version    int
		PrivateKey asn1.RawValue
	}
	if _, err := asn1.Unmarshal(der, &k); err != nil {
		return nil, invalidKey(problem)
	}
	// The same key, on the curve that x509 knows by its name, which checks
	// the key as it checks any other.
	named, err := asn1.Marshal(struct {
		Version    int
		PrivateKey asn1.RawValue
		Curve      asn1.ObjectIdentifier `asn1:"explicit,tag:0"`
	}{k.Version, k.PrivateKey, curve})
	if err != nil {
		return nil, invalidKey(problem)
	}
	defer clear(named)
	key, err := x509.ParseECPrivateKey(named)
	if err != nil {
		return nil, invalidKey(problem)
	}
	return key, nil
}

// The curves that the master accepts, with the OIDs that name them (RFC
// 5480), and the type of the field of each (RFC 3279).
var (
	acceptedCurves = []struct {
		oid   asn1.ObjectIdentifier
		curve elliptic.Curve
	}{
		{asn1.ObjectIdentifier{1, 2, 840, 10045, 3, 1, 7}, elliptic.P256()},
		{asn1.ObjectIdentifier{1, 3, 132, 0, 34}, elliptic.P384()},
		{asn1.ObjectIdentifier{1, 3, 132, 0, 35}, elliptic.P521()},
	}
	oidPrimeField = asn1.ObjectIdentifier{1, 2, 840, 10045, 1, 1}
)

// explicitCurve returns the OID of the curve whose explicit ECParameters
// (RFC 3279) are params, or nil when it isn't one that the master accepts.
// They're its parameters when each is the curve's: the prime, the
// coefficients, the base point, compressed or not, the order, and the
// cofactor, if they give it. A curve with another base point is another
// curve (CVE-2020-0601). The version and the seed say how the curve was
// made, and don't matter. explicit is false when params aren't explicit
// ECParameters: they name a curve, or are invalid.
func explicitCurve(params []byte) (curve asn1.ObjectIdentifier, explicit bool) {
	var p struct {
		Version int
		FieldID struct {
			FieldType  asn1.ObjectIdentifier
			Parameters asn1.RawValue
		}
		Curve struct {
			A, B []byte
			Seed asn1.BitString `asn1:"optional"`
		}
		Base     []byte
		Order    *big.Int
		Cofactor *big.Int `asn1:"optional"`
	}
	if rest, err := asn1.Unmarshal(params, &p); err != nil || len(rest) != 0 {
		return nil, false
	}
	// The field of a curve over a prime field is the prime. Others, of
	// characteristic two, aren't the master's.
	if !p.FieldID.FieldType.Equal(oidPrimeField) {
		return nil, true
	}
	var prime *big.Int
	if rest, err := asn1.Unmarshal(p.FieldID.Parameters.FullBytes, &prime); err != nil || len(rest) != 0 {
		return nil, false
	}
	if p.Cofactor != nil && p.Cofactor.Cmp(big.NewInt(1)) != 0 {
		return nil, true
	}
	for _, c := range acceptedCurves {
		cp := c.curve.Params()
		size := (cp.BitSize + 7) / 8
		x, y := cp.Gx.FillBytes(make([]byte, size)), cp.Gy.FillBytes(make([]byte, size))
		uncompressed := append(append([]byte{4}, x...), y...)
		compressed := elliptic.MarshalCompressed(c.curve, cp.Gx, cp.Gy)
		// The coefficient a of each is -3. Some encoders drop the leading
		// zeros of the coefficients, which are numbers.
		a := new(big.Int).Sub(cp.P, big.NewInt(3))
		if prime.Cmp(cp.P) == 0 && new(big.Int).SetBytes(p.Curve.A).Cmp(a) == 0 &&
			new(big.Int).SetBytes(p.Curve.B).Cmp(cp.B) == 0 && p.Order.Cmp(cp.N) == 0 &&
			(bytes.Equal(p.Base, uncompressed) || bytes.Equal(p.Base, compressed)) {
			return c.oid, true
		}
	}
	return nil, true
}

// paramsError returns the error about an EC private key that x509 can't
// parse, whose ECParameters (RFC 5480) are params, which aren't explicit:
// ssh_key_unsupported, which names its curve, unless it's one that the
// master accepts, or params name no curve, when the key is ssh_key_invalid,
// for the reason problem.
func paramsError(params []byte, problem string) error {
	var curve asn1.ObjectIdentifier
	if rest, err := asn1.Unmarshal(params, &curve); err == nil && len(rest) == 0 {
		switch name, ok := curves[curve.String()]; {
		case !ok:
			return unsupported(fmt.Sprintf("%.64s", "ECDSA on the curve "+curve.String()))
		case name == "P-256" || name == "P-384" || name == "P-521":
			return invalidKey(problem)
		default:
			return unsupported("ECDSA " + name)
		}
	}
	return invalidKey(problem)
}
