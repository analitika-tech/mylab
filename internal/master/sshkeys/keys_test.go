package sshkeys_test

import (
	"bytes"
	"crypto"
	"crypto/ecdh"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/mldsa"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/asn1"
	"encoding/pem"
	"math/big"
	"strings"
	"sync"
	"testing"

	"golang.org/x/crypto/ssh"
)

// testKeys are private keys of each type, which the tests import. No test
// key is committed: they're generated when the tests run.
type testKeys struct {
	// The types that the master accepts.
	ed25519          ed25519.PrivateKey
	p256, p384, p521 *ecdsa.PrivateKey
	rsa              *rsa.PrivateKey
	// Types that it doesn't.
	rsa1024 *rsa.PrivateKey
	p224    *ecdsa.PrivateKey
	x25519  *ecdh.PrivateKey
	mldsa65 *mldsa.PrivateKey
}

// keys returns the test keys, which it generates once: RSA keys take a
// while.
var keys = sync.OnceValue(func() testKeys {
	must := func(err error) {
		if err != nil {
			panic(err)
		}
	}
	var k testKeys
	var err error
	_, k.ed25519, err = ed25519.GenerateKey(rand.Reader)
	must(err)
	for _, c := range []struct {
		curve elliptic.Curve
		key   **ecdsa.PrivateKey
	}{{elliptic.P224(), &k.p224}, {elliptic.P256(), &k.p256}, {elliptic.P384(), &k.p384}, {elliptic.P521(), &k.p521}} {
		*c.key, err = ecdsa.GenerateKey(c.curve, rand.Reader)
		must(err)
	}
	k.rsa, err = rsa.GenerateKey(rand.Reader, 2048)
	must(err)
	k.rsa1024, err = rsa.GenerateKey(rand.Reader, 1024) //nolint:gosec // G403: the key that the master refuses as too short.
	must(err)
	k.x25519, err = ecdh.X25519().GenerateKey(rand.Reader)
	must(err)
	k.mldsa65, err = mldsa.GenerateKey(mldsa.MLDSA65())
	must(err)
	return k
})

// garbage is bytes that are no key in any format, nor DER.
var garbage = bytes.Repeat([]byte{0xa5}, 64)

// pemBlock returns the PEM of a block of the type that holds der, with the
// headers, given as name, value pairs.
func pemBlock(typ string, der []byte, headers ...string) []byte {
	b := &pem.Block{Type: typ, Bytes: der}
	if len(headers) > 0 {
		b.Headers = map[string]string{}
		for i := 0; i+1 < len(headers); i += 2 {
			b.Headers[headers[i]] = headers[i+1]
		}
	}
	return pem.EncodeToMemory(b)
}

// openSSH returns key in OpenSSH's format, with the comment, as ssh-keygen
// writes it.
func openSSH(t *testing.T, key crypto.PrivateKey, comment string) []byte {
	t.Helper()
	b, err := ssh.MarshalPrivateKey(key, comment)
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(b)
}

// openSSHWithPassphrase returns key in OpenSSH's format, protected by a
// passphrase.
func openSSHWithPassphrase(t *testing.T, key crypto.PrivateKey) []byte {
	t.Helper()
	b, err := ssh.MarshalPrivateKeyWithPassphrase(key, "laptop", []byte("correct horse battery staple"))
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(b)
}

// pkcs8 returns key as a PKCS #8 PRIVATE KEY block.
func pkcs8(t *testing.T, key any) []byte {
	t.Helper()
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	return pemBlock("PRIVATE KEY", der)
}

// pkcs1 returns key as a PKCS #1 RSA PRIVATE KEY block.
func pkcs1(key *rsa.PrivateKey) []byte {
	return pemBlock("RSA PRIVATE KEY", x509.MarshalPKCS1PrivateKey(key))
}

// sec1 returns key as a SEC 1 EC PRIVATE KEY block.
func sec1(t *testing.T, key *ecdsa.PrivateKey) []byte {
	t.Helper()
	der, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	return pemBlock("EC PRIVATE KEY", der)
}

// derOf returns the DER of v, as asn1 marshals it.
func derOf(t *testing.T, v any) []byte {
	t.Helper()
	der, err := asn1.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return der
}

// The OIDs of the keys that the tests build by hand.
var (
	oidECDSA           = asn1.ObjectIdentifier{1, 2, 840, 10045, 2, 1}
	oidDSA             = asn1.ObjectIdentifier{1, 2, 840, 10040, 4, 1}
	oidRSA             = asn1.ObjectIdentifier{1, 2, 840, 113549, 1, 1, 1}
	oidRSAPSS          = asn1.ObjectIdentifier{1, 2, 840, 113549, 1, 1, 10}
	oidEd25519         = asn1.ObjectIdentifier{1, 3, 101, 112}
	oidEd448           = asn1.ObjectIdentifier{1, 3, 101, 113}
	oidP256            = asn1.ObjectIdentifier{1, 2, 840, 10045, 3, 1, 7}
	oidSecp256k1       = asn1.ObjectIdentifier{1, 3, 132, 0, 10}
	oidBrainpoolP384r1 = asn1.ObjectIdentifier{1, 3, 36, 3, 3, 2, 8, 1, 1, 11}
	oidUnknown         = asn1.ObjectIdentifier{1, 2, 3, 4}
)

// ecParams are explicit ECParameters (RFC 3279), which give a curve rather
// than naming it.
type ecParams struct {
	Version int
	FieldID struct {
		FieldType asn1.ObjectIdentifier
		// Parameters are the prime of a prime field, or the
		// Characteristic-two of a field of characteristic two.
		Parameters any
	}
	Curve struct {
		A, B []byte
		Seed asn1.BitString `asn1:"optional"`
	}
	Base     []byte
	Order    *big.Int
	Cofactor *big.Int `asn1:"optional"`
}

// explicitParams returns the explicit ECParameters of the curve, one of
// NIST's, as LibreSSL writes them: with a seed, the base point
// uncompressed, and the cofactor. They share nothing with the curve, and
// may be changed.
func explicitParams(curve elliptic.Curve) ecParams {
	cp := curve.Params()
	size := (cp.BitSize + 7) / 8
	var p ecParams
	p.Version = 1
	p.FieldID.FieldType = asn1.ObjectIdentifier{1, 2, 840, 10045, 1, 1}
	p.FieldID.Parameters = new(big.Int).Set(cp.P)
	// The coefficient a of NIST's curves is -3.
	p.Curve.A = new(big.Int).Sub(cp.P, big.NewInt(3)).FillBytes(make([]byte, size))
	p.Curve.B = cp.B.FillBytes(make([]byte, size))
	p.Curve.Seed = asn1.BitString{Bytes: bytes.Repeat([]byte{0xc4}, 20), BitLength: 160}
	p.Base = append(append([]byte{4}, cp.Gx.FillBytes(make([]byte, size))...), cp.Gy.FillBytes(make([]byte, size))...)
	p.Order = new(big.Int).Set(cp.N)
	p.Cofactor = big.NewInt(1)
	return p
}

// scalar returns the private key of key, as SEC 1 encodes it: fixed-length.
func scalar(t *testing.T, key *ecdsa.PrivateKey) []byte {
	t.Helper()
	d, err := key.Bytes()
	if err != nil {
		t.Fatal(err)
	}
	return d
}

// pkcs8Of returns a PRIVATE KEY block (PKCS #8, RFC 5208) of a key of the
// algorithm, with the parameters, unless they're nil, whose private key is
// privateKey.
func pkcs8Of(t *testing.T, algorithm asn1.ObjectIdentifier, params any, privateKey []byte) []byte {
	t.Helper()
	k := struct {
		Version    int
		Algo       pkix.AlgorithmIdentifier
		PrivateKey []byte
	}{Algo: pkix.AlgorithmIdentifier{Algorithm: algorithm}, PrivateKey: privateKey}
	if params != nil {
		k.Algo.Parameters = asn1.RawValue{FullBytes: derOf(t, params)}
	}
	return pemBlock("PRIVATE KEY", derOf(t, k))
}

// ecKey returns the DER of an EC private key (SEC 1, RFC 5915), whose
// private key is scalar, with the ECParameters, unless they're nil.
func ecKey(t *testing.T, params any, scalar []byte) []byte {
	t.Helper()
	k := struct {
		Version    int
		PrivateKey []byte
		// Params is the [0] that holds the ECParameters: asn1 marshals a
		// RawValue as it is.
		Params asn1.RawValue `asn1:"optional"`
	}{Version: 1, PrivateKey: scalar}
	if params != nil {
		k.Params = asn1.RawValue{Class: asn1.ClassContextSpecific, Tag: 0, IsCompound: true, Bytes: derOf(t, params)}
	}
	return derOf(t, k)
}

// sec1Of returns an EC PRIVATE KEY block of a key whose private key is
// scalar, with the ECParameters, unless they're nil.
func sec1Of(t *testing.T, params any, scalar []byte) []byte {
	t.Helper()
	return pemBlock("EC PRIVATE KEY", ecKey(t, params, scalar))
}

// openSSHOf returns an OPENSSH PRIVATE KEY block (OpenSSH's PROTOCOL.key)
// of one key of the type, whose public key is the type followed by pub. It
// isn't encrypted when cipher is "none", and is otherwise as a passphrase
// would protect it, except that its private section is garbage, which
// nothing decrypts.
func openSSHOf(keyType, cipher string, pub []byte) []byte {
	kdf, kdfOptions := "none", ""
	if cipher != "none" {
		kdf = "bcrypt"
		kdfOptions = string(ssh.Marshal(struct {
			Salt   []byte
			Rounds uint32
		}{bytes.Repeat([]byte{1}, 16), 16}))
	}
	private := ssh.Marshal(struct {
		Check1, Check2 uint32
		KeyType        string
		Rest           []byte `ssh:"rest"`
	}{7, 7, keyType, garbage})
	envelope := ssh.Marshal(struct {
		CipherName, KdfName, KdfOptions string
		NumKeys                         uint32
		PubKey, PrivKeyBlock            []byte
	}{cipher, kdf, kdfOptions, 1, append(ssh.Marshal(struct{ Type string }{keyType}), pub...), private})
	return pemBlock("OPENSSH PRIVATE KEY", append([]byte("openssh-key-v1\x00"), envelope...))
}

// skEd25519PublicKey returns the fields of the public key of an Ed25519
// security key after its type, as OpenSSH's PROTOCOL.u2f gives them.
func skEd25519PublicKey() []byte {
	return ssh.Marshal(struct {
		Key         []byte
		Application string
	}{bytes.Repeat([]byte{7}, ed25519.PublicKeySize), "ssh:"})
}

// authorizedKey returns pub as an authorized_keys line, without a comment.
func authorizedKey(pub ssh.PublicKey) string {
	return strings.TrimSuffix(string(ssh.MarshalAuthorizedKey(pub)), "\n")
}

// publicKey returns the public key of key, as SSH has it.
func publicKey(t *testing.T, key crypto.Signer) ssh.PublicKey {
	t.Helper()
	pub, err := ssh.NewPublicKey(key.Public())
	if err != nil {
		t.Fatal(err)
	}
	return pub
}

// pemLines returns copies of the lines of base64 of the PEM blocks in in:
// the key material, as PEM holds it. They're copies, which outlive in when
// it's wiped.
func pemLines(in []byte) [][]byte {
	var lines [][]byte
	for line := range bytes.Lines(in) {
		line = bytes.TrimSpace(line)
		if len(line) >= 16 && !bytes.HasPrefix(line, []byte("-----")) {
			lines = append(lines, bytes.Clone(line))
		}
	}
	return lines
}
