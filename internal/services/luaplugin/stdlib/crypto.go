package stdlib

import (
	"crypto"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/hkdf"
	"crypto/hmac"
	"crypto/md5"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/sha3"
	"crypto/sha512"
	"crypto/subtle"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"hash"
	"hash/crc32"
	"math/big"
	"sort"
	"strings"

	"github.com/google/uuid"
	"golang.org/x/crypto/blake2b"
	"golang.org/x/crypto/chacha20poly1305"
	"golang.org/x/crypto/scrypt"

	lua "github.com/TheSlopMachine/gopher-lua"
	"github.com/TheSlopMachine/llm-router/internal/services/luaplugin/luavalue"
	pluginspec "github.com/TheSlopMachine/llm-router/internal/services/luaplugin/spec"
)

// hashConstructors are the algorithms of crypto.hash and crypto.hmac.
var hashConstructors = map[string]func() hash.Hash{
	"md5":         md5.New,
	"sha1":        sha1.New,
	"sha224":      sha256.New224,
	"sha256":      sha256.New,
	"sha384":      sha512.New384,
	"sha512":      sha512.New,
	"sha3-256":    func() hash.Hash { return sha3.New256() },
	"sha3-512":    func() hash.Hash { return sha3.New512() },
	"blake2b-256": func() hash.Hash { h, _ := blake2b.New256(nil); return h },
	"blake2b-512": func() hash.Hash { h, _ := blake2b.New512(nil); return h },
}

func hashFor(L *lua.LState, name string, allowCRC bool) func() hash.Hash {
	if name == "crc32" && allowCRC {
		return func() hash.Hash { return crc32.NewIEEE() }
	}
	constructor, ok := hashConstructors[name]
	if !ok {
		L.RaiseError("crypto: unknown hash %q", name)
	}
	return constructor
}

// EncodeOutput renders bytes in a crypto output form.
func EncodeOutput(data []byte, output string) (string, error) {
	switch output {
	case "", "raw":
		return string(data), nil
	case "hex":
		return hex.EncodeToString(data), nil
	case "base64":
		return base64.StdEncoding.EncodeToString(data), nil
	case "base64url":
		return base64.RawURLEncoding.EncodeToString(data), nil
	default:
		return "", fmt.Errorf("unknown output %q", output)
	}
}

func pushOutput(L *lua.LState, data []byte, output string) {
	text, err := EncodeOutput(data, output)
	if err != nil {
		L.RaiseError("crypto: %s", err.Error())
	}
	pushString(L, text)
}

// Hash computes a digest by name.
func Hash(name string, data []byte) ([]byte, error) {
	if name == "crc32" {
		sum := crc32.ChecksumIEEE(data)
		return []byte{byte(sum >> 24), byte(sum >> 16), byte(sum >> 8), byte(sum)}, nil
	}
	constructor, ok := hashConstructors[name]
	if !ok {
		return nil, fmt.Errorf("unknown hash %q", name)
	}
	h := constructor()
	h.Write(data)
	return h.Sum(nil), nil
}

func cryptoHashFor(name string) crypto.Hash {
	switch name {
	case "sha1":
		return crypto.SHA1
	case "sha256":
		return crypto.SHA256
	case "sha384":
		return crypto.SHA384
	case "sha512":
		return crypto.SHA512
	}
	return 0
}

// parseKey reads a PEM or JWK key.
func parseKey(text string, private bool) (any, error) {
	trimmed := strings.TrimSpace(text)
	if strings.HasPrefix(trimmed, "{") {
		return parseJWK([]byte(trimmed), private)
	}
	block, _ := pem.Decode([]byte(trimmed))
	if block == nil {
		return nil, errors.New("key is neither PEM nor JWK")
	}
	if private {
		if key, err := x509.ParsePKCS8PrivateKey(block.Bytes); err == nil {
			return key, nil
		}
		if key, err := x509.ParsePKCS1PrivateKey(block.Bytes); err == nil {
			return key, nil
		}
		if key, err := x509.ParseECPrivateKey(block.Bytes); err == nil {
			return key, nil
		}
		return nil, errors.New("unsupported private key")
	}
	if key, err := x509.ParsePKIXPublicKey(block.Bytes); err == nil {
		return key, nil
	}
	if key, err := x509.ParsePKCS1PublicKey(block.Bytes); err == nil {
		return key, nil
	}
	if certificate, err := x509.ParseCertificate(block.Bytes); err == nil {
		return certificate.PublicKey, nil
	}
	return nil, errors.New("unsupported public key")
}

func decodeJWKField(value string) ([]byte, error) {
	return base64.RawURLEncoding.DecodeString(strings.TrimRight(value, "="))
}

func parseJWK(raw []byte, private bool) (any, error) {
	var fields map[string]string
	if err := json.Unmarshal(raw, &fields); err != nil {
		return nil, fmt.Errorf("invalid JWK: %w", err)
	}
	field := func(name string) (*big.Int, error) {
		value, err := decodeJWKField(fields[name])
		if err != nil || len(value) == 0 {
			return nil, fmt.Errorf("invalid JWK field %q", name)
		}
		return new(big.Int).SetBytes(value), nil
	}
	switch fields["kty"] {
	case "RSA":
		n, err := field("n")
		if err != nil {
			return nil, err
		}
		e, err := field("e")
		if err != nil {
			return nil, err
		}
		public := rsa.PublicKey{N: n, E: int(e.Int64())}
		if !private {
			return &public, nil
		}
		d, err := field("d")
		if err != nil {
			return nil, err
		}
		p, err := field("p")
		if err != nil {
			return nil, err
		}
		q, err := field("q")
		if err != nil {
			return nil, err
		}
		key := &rsa.PrivateKey{PublicKey: public, D: d, Primes: []*big.Int{p, q}}
		key.Precompute()
		return key, nil
	case "EC":
		var curve elliptic.Curve
		switch fields["crv"] {
		case "P-256":
			curve = elliptic.P256()
		case "P-384":
			curve = elliptic.P384()
		default:
			return nil, fmt.Errorf("unsupported curve %q", fields["crv"])
		}
		x, err := field("x")
		if err != nil {
			return nil, err
		}
		y, err := field("y")
		if err != nil {
			return nil, err
		}
		public := ecdsa.PublicKey{Curve: curve, X: x, Y: y}
		if !private {
			return &public, nil
		}
		d, err := field("d")
		if err != nil {
			return nil, err
		}
		return &ecdsa.PrivateKey{PublicKey: public, D: d}, nil
	case "OKP":
		if fields["crv"] != "Ed25519" {
			return nil, fmt.Errorf("unsupported curve %q", fields["crv"])
		}
		x, err := decodeJWKField(fields["x"])
		if err != nil {
			return nil, err
		}
		if !private {
			return ed25519.PublicKey(x), nil
		}
		d, err := decodeJWKField(fields["d"])
		if err != nil {
			return nil, err
		}
		return ed25519.NewKeyFromSeed(d), nil
	}
	return nil, fmt.Errorf("unsupported key type %q", fields["kty"])
}

// Sign signs data with a PEM or JWK private key.
func Sign(algorithm, keyText string, data []byte) ([]byte, error) {
	key, err := parseKey(keyText, true)
	if err != nil {
		return nil, err
	}
	digest := func(name string) ([]byte, crypto.Hash) {
		sum, _ := Hash(name, data)
		return sum, cryptoHashFor(name)
	}
	switch algorithm {
	case "rs256", "rs384", "rs512", "ps256", "ps512":
		rsaKey, ok := key.(*rsa.PrivateKey)
		if !ok {
			return nil, errors.New("the algorithm needs an RSA key")
		}
		sum, hashID := digest("sha" + algorithm[2:])
		if algorithm[0] == 'p' {
			return rsa.SignPSS(rand.Reader, rsaKey, hashID, sum, &rsa.PSSOptions{SaltLength: rsa.PSSSaltLengthEqualsHash})
		}
		return rsa.SignPKCS1v15(rand.Reader, rsaKey, hashID, sum)
	case "es256", "es384":
		ecKey, ok := key.(*ecdsa.PrivateKey)
		if !ok {
			return nil, errors.New("the algorithm needs an EC key")
		}
		sum, _ := digest("sha" + algorithm[2:])
		r, s, err := ecdsa.Sign(rand.Reader, ecKey, sum)
		if err != nil {
			return nil, err
		}
		size := (ecKey.Curve.Params().BitSize + 7) / 8
		signature := make([]byte, 2*size)
		r.FillBytes(signature[:size])
		s.FillBytes(signature[size:])
		return signature, nil
	case "ed25519":
		edKey, ok := key.(ed25519.PrivateKey)
		if !ok {
			return nil, errors.New("the algorithm needs an Ed25519 key")
		}
		return ed25519.Sign(edKey, data), nil
	}
	return nil, fmt.Errorf("unknown signature algorithm %q", algorithm)
}

// Verify checks a signature with a PEM or JWK public key.
func Verify(algorithm, keyText string, data, signature []byte) (bool, error) {
	key, err := parseKey(keyText, false)
	if err != nil {
		return false, err
	}
	switch algorithm {
	case "rs256", "rs384", "rs512", "ps256", "ps512":
		rsaKey, ok := key.(*rsa.PublicKey)
		if !ok {
			return false, errors.New("the algorithm needs an RSA key")
		}
		sum, _ := Hash("sha"+algorithm[2:], data)
		hashID := cryptoHashFor("sha" + algorithm[2:])
		if algorithm[0] == 'p' {
			return rsa.VerifyPSS(rsaKey, hashID, sum, signature, nil) == nil, nil
		}
		return rsa.VerifyPKCS1v15(rsaKey, hashID, sum, signature) == nil, nil
	case "es256", "es384":
		ecKey, ok := key.(*ecdsa.PublicKey)
		if !ok {
			return false, errors.New("the algorithm needs an EC key")
		}
		size := (ecKey.Curve.Params().BitSize + 7) / 8
		if len(signature) != 2*size {
			return false, nil
		}
		sum, _ := Hash("sha"+algorithm[2:], data)
		r := new(big.Int).SetBytes(signature[:size])
		s := new(big.Int).SetBytes(signature[size:])
		return ecdsa.Verify(ecKey, sum, r, s), nil
	case "ed25519":
		edKey, ok := key.(ed25519.PublicKey)
		if !ok {
			return false, errors.New("the algorithm needs an Ed25519 key")
		}
		return ed25519.Verify(edKey, data, signature), nil
	}
	return false, fmt.Errorf("unknown signature algorithm %q", algorithm)
}

func base64URL(data []byte) string { return base64.RawURLEncoding.EncodeToString(data) }

func publicJWK(key any) (map[string]string, error) {
	switch typed := key.(type) {
	case *rsa.PublicKey:
		return map[string]string{"kty": "RSA", "n": base64URL(typed.N.Bytes()), "e": base64URL(big.NewInt(int64(typed.E)).Bytes())}, nil
	case *ecdsa.PublicKey:
		size := (typed.Curve.Params().BitSize + 7) / 8
		x := make([]byte, size)
		y := make([]byte, size)
		typed.X.FillBytes(x)
		typed.Y.FillBytes(y)
		return map[string]string{"kty": "EC", "crv": typed.Curve.Params().Name, "x": base64URL(x), "y": base64URL(y)}, nil
	case ed25519.PublicKey:
		return map[string]string{"kty": "OKP", "crv": "Ed25519", "x": base64URL(typed)}, nil
	case *ecdh.PublicKey:
		return map[string]string{"kty": "OKP", "crv": "X25519", "x": base64URL(typed.Bytes())}, nil
	}
	return nil, errors.New("unsupported public key")
}

// JWKThumbprint computes the RFC 7638 thumbprint of a JWK.
func JWKThumbprint(fields map[string]string) (string, error) {
	var members []string
	switch fields["kty"] {
	case "RSA":
		members = []string{"e", "kty", "n"}
	case "EC":
		members = []string{"crv", "kty", "x", "y"}
	case "OKP":
		members = []string{"crv", "kty", "x"}
	default:
		return "", fmt.Errorf("unsupported key type %q", fields["kty"])
	}
	sort.Strings(members)
	parts := make([]string, 0, len(members))
	for _, name := range members {
		value, ok := fields[name]
		if !ok {
			return "", fmt.Errorf("JWK is missing %q", name)
		}
		encoded, _ := json.Marshal(value)
		parts = append(parts, fmt.Sprintf("%q:%s", name, encoded))
	}
	sum := sha256.Sum256([]byte("{" + strings.Join(parts, ",") + "}"))
	return base64URL(sum[:]), nil
}

func generateKey(kind string) (privatePEM, publicPEM string, jwk map[string]string, err error) {
	var private any
	var public any
	switch kind {
	case "rsa-2048", "rsa-4096":
		bits := 2048
		if kind == "rsa-4096" {
			bits = 4096
		}
		key, generateError := rsa.GenerateKey(rand.Reader, bits)
		if generateError != nil {
			return "", "", nil, generateError
		}
		private, public = key, &key.PublicKey
	case "p256", "p384":
		curve := elliptic.P256()
		if kind == "p384" {
			curve = elliptic.P384()
		}
		key, generateError := ecdsa.GenerateKey(curve, rand.Reader)
		if generateError != nil {
			return "", "", nil, generateError
		}
		private, public = key, &key.PublicKey
	case "ed25519":
		publicKey, privateKey, generateError := ed25519.GenerateKey(rand.Reader)
		if generateError != nil {
			return "", "", nil, generateError
		}
		private, public = privateKey, publicKey
	case "x25519":
		key, generateError := ecdh.X25519().GenerateKey(rand.Reader)
		if generateError != nil {
			return "", "", nil, generateError
		}
		private, public = key, key.PublicKey()
	default:
		return "", "", nil, fmt.Errorf("unknown key kind %q", kind)
	}
	privateDER, err := x509.MarshalPKCS8PrivateKey(private)
	if err != nil {
		return "", "", nil, err
	}
	publicDER, err := x509.MarshalPKIXPublicKey(public)
	if err != nil {
		return "", "", nil, err
	}
	jwk, err = publicJWK(public)
	if err != nil {
		return "", "", nil, err
	}
	privatePEM = string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: privateDER}))
	publicPEM = string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: publicDER}))
	return privatePEM, publicPEM, jwk, nil
}

// Cipher identifies one symmetric cipher of crypto.encrypt.
type cipherSpec struct {
	keySize int
	mode    string
}

var ciphers = map[string]cipherSpec{
	"aes-128-gcm":        {16, "gcm"},
	"aes-256-gcm":        {32, "gcm"},
	"chacha20-poly1305":  {32, "chacha"},
	"xchacha20-poly1305": {32, "xchacha"},
	"aes-128-cbc":        {16, "cbc"},
	"aes-256-cbc":        {32, "cbc"},
	"aes-128-ctr":        {16, "ctr"},
	"aes-256-ctr":        {32, "ctr"},
}

func aead(spec cipherSpec, key []byte) (cipher.AEAD, error) {
	switch spec.mode {
	case "gcm":
		block, err := aes.NewCipher(key)
		if err != nil {
			return nil, err
		}
		return cipher.NewGCM(block)
	case "chacha":
		return chacha20poly1305.New(key)
	case "xchacha":
		return chacha20poly1305.NewX(key)
	}
	return nil, nil
}

// Encrypt runs crypto.encrypt and returns data, nonce and tag.
func Encrypt(name string, key, nonce, data, aad []byte) ([]byte, []byte, []byte, error) {
	spec, ok := ciphers[name]
	if !ok {
		return nil, nil, nil, fmt.Errorf("unknown cipher %q", name)
	}
	if len(key) != spec.keySize {
		return nil, nil, nil, fmt.Errorf("%s needs a %d byte key", name, spec.keySize)
	}
	if sealer, err := aead(spec, key); err != nil {
		return nil, nil, nil, err
	} else if sealer != nil {
		if nonce == nil {
			nonce = make([]byte, sealer.NonceSize())
			if _, err := rand.Read(nonce); err != nil {
				return nil, nil, nil, err
			}
		}
		if len(nonce) != sealer.NonceSize() {
			return nil, nil, nil, fmt.Errorf("%s needs a %d byte nonce", name, sealer.NonceSize())
		}
		sealed := sealer.Seal(nil, nonce, data, aad)
		return sealed, nonce, sealed[len(sealed)-sealer.Overhead():], nil
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, nil, nil, err
	}
	if nonce == nil {
		nonce = make([]byte, aes.BlockSize)
		if _, err := rand.Read(nonce); err != nil {
			return nil, nil, nil, err
		}
	}
	if len(nonce) != aes.BlockSize {
		return nil, nil, nil, fmt.Errorf("%s needs a 16 byte nonce", name)
	}
	if spec.mode == "ctr" {
		output := make([]byte, len(data))
		cipher.NewCTR(block, nonce).XORKeyStream(output, data)
		return output, nonce, nil, nil
	}
	padding := aes.BlockSize - len(data)%aes.BlockSize
	padded := append(append([]byte{}, data...), bytesRepeat(byte(padding), padding)...)
	output := make([]byte, len(padded))
	cipher.NewCBCEncrypter(block, nonce).CryptBlocks(output, padded)
	return output, nonce, nil, nil
}

func bytesRepeat(value byte, count int) []byte {
	output := make([]byte, count)
	for i := range output {
		output[i] = value
	}
	return output
}

// Decrypt runs crypto.decrypt.
func Decrypt(name string, key, nonce, data, aad []byte) ([]byte, error) {
	spec, ok := ciphers[name]
	if !ok {
		return nil, fmt.Errorf("unknown cipher %q", name)
	}
	if len(key) != spec.keySize {
		return nil, fmt.Errorf("%s needs a %d byte key", name, spec.keySize)
	}
	if opener, err := aead(spec, key); err != nil {
		return nil, err
	} else if opener != nil {
		if len(nonce) != opener.NonceSize() {
			return nil, fmt.Errorf("%s needs a %d byte nonce", name, opener.NonceSize())
		}
		return opener.Open(nil, nonce, data, aad)
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	if len(nonce) != aes.BlockSize {
		return nil, fmt.Errorf("%s needs a 16 byte nonce", name)
	}
	if spec.mode == "ctr" {
		output := make([]byte, len(data))
		cipher.NewCTR(block, nonce).XORKeyStream(output, data)
		return output, nil
	}
	if len(data) == 0 || len(data)%aes.BlockSize != 0 {
		return nil, errors.New("ciphertext is not a whole number of blocks")
	}
	output := make([]byte, len(data))
	cipher.NewCBCDecrypter(block, nonce).CryptBlocks(output, data)
	padding := int(output[len(output)-1])
	if padding == 0 || padding > aes.BlockSize {
		return nil, errors.New("invalid padding")
	}
	for _, b := range output[len(output)-padding:] {
		if int(b) != padding {
			return nil, errors.New("invalid padding")
		}
	}
	return output[:len(output)-padding], nil
}

func optionalBytes(options *luavalue.Options, field string) []byte {
	if !options.Has(field) {
		return nil
	}
	return []byte(options.String(field, ""))
}

// OpenCrypto builds the crypto module.
func OpenCrypto(L *lua.LState) *lua.LTable {
	module := L.NewTable()
	function(L, module, "hash", func(L *lua.LState) int {
		name := L.CheckString(1)
		hashFor(L, name, true)
		sum, _ := Hash(name, []byte(L.CheckString(2)))
		pushOutput(L, sum, L.OptString(3, "raw"))
		return 1
	})
	for _, name := range []string{"sha256", "sha1", "sha512", "md5"} {
		name := name
		function(L, module, name, func(L *lua.LState) int {
			sum, _ := Hash(name, []byte(L.CheckString(1)))
			pushOutput(L, sum, L.OptString(2, "raw"))
			return 1
		})
	}
	function(L, module, "hmac", func(L *lua.LState) int {
		constructor := hashFor(L, L.CheckString(1), false)
		mac := hmac.New(constructor, []byte(L.CheckString(2)))
		mac.Write([]byte(L.CheckString(3)))
		pushOutput(L, mac.Sum(nil), L.OptString(4, "raw"))
		return 1
	})
	function(L, module, "random", func(L *lua.LState) int {
		length := L.CheckInt(1)
		if length < 1 || length > pluginspec.RandomBytes {
			L.ArgError(1, "length must be from 1 to 4096")
		}
		data := make([]byte, length)
		if _, err := rand.Read(data); err != nil {
			L.RaiseError("crypto.random: %s", err.Error())
		}
		pushOutput(L, data, L.OptString(2, "raw"))
		return 1
	})
	function(L, module, "uuid", func(L *lua.LState) int {
		L.Push(lua.LString(uuid.NewString()))
		return 1
	})
	function(L, module, "uuid7", func(L *lua.LState) int {
		value, err := uuid.NewV7()
		if err != nil {
			L.RaiseError("crypto.uuid7: %s", err.Error())
		}
		L.Push(lua.LString(value.String()))
		return 1
	})
	function(L, module, "uuid5", func(L *lua.LState) int {
		namespace, err := uuid.Parse(L.CheckString(1))
		if err != nil {
			L.ArgError(1, "namespace must be a UUID")
		}
		L.Push(lua.LString(uuid.NewSHA1(namespace, []byte(L.CheckString(2))).String()))
		return 1
	})
	function(L, module, "equal", func(L *lua.LState) int {
		L.Push(lua.LBool(subtle.ConstantTimeCompare([]byte(L.CheckString(1)), []byte(L.CheckString(2))) == 1))
		return 1
	})
	function(L, module, "pbkdf2", func(L *lua.LState) int {
		options := luavalue.CheckOptions(L, L.CheckTable(1), "crypto.pbkdf2", "password", "salt", "iterations", "length", "hash", "output")
		key, err := pbkdf2.Key(hashFor(L, options.String("hash", "sha256"), false), options.String("password", ""),
			[]byte(options.String("salt", "")), options.Integer("iterations", 100000, 1, pluginspec.PBKDF2Iterations), options.Integer("length", 32, 1, 1024))
		if err != nil {
			L.RaiseError("crypto.pbkdf2: %s", err.Error())
		}
		pushOutput(L, key, options.String("output", "raw"))
		return 1
	})
	function(L, module, "hkdf", func(L *lua.LState) int {
		options := luavalue.CheckOptions(L, L.CheckTable(1), "crypto.hkdf", "secret", "salt", "info", "length", "hash", "output")
		key, err := hkdf.Key(hashFor(L, options.String("hash", "sha256"), false), []byte(options.String("secret", "")),
			[]byte(options.String("salt", "")), options.String("info", ""), options.Integer("length", 32, 1, 8160))
		if err != nil {
			L.RaiseError("crypto.hkdf: %s", err.Error())
		}
		pushOutput(L, key, options.String("output", "raw"))
		return 1
	})
	function(L, module, "scrypt", func(L *lua.LState) int {
		options := luavalue.CheckOptions(L, L.CheckTable(1), "crypto.scrypt", "password", "salt", "n", "r", "p", "length", "output")
		n := options.Integer("n", 32768, 2, pluginspec.ScryptCost)
		if n&(n-1) != 0 {
			options.Fail("n", "must be a power of two")
		}
		key, err := scrypt.Key([]byte(options.String("password", "")), []byte(options.String("salt", "")), n,
			options.Integer("r", 8, 1, 64), options.Integer("p", 1, 1, 16), options.Integer("length", 32, 1, 1024))
		if err != nil {
			L.RaiseError("crypto.scrypt: %s", err.Error())
		}
		pushOutput(L, key, options.String("output", "raw"))
		return 1
	})
	function(L, module, "encrypt", func(L *lua.LState) int {
		options := luavalue.CheckOptions(L, L.CheckTable(1), "crypto.encrypt", "cipher", "key", "nonce", "data", "aad")
		data, nonce, tag, err := Encrypt(options.String("cipher", ""), []byte(options.String("key", "")),
			optionalBytes(options, "nonce"), []byte(options.String("data", "")), optionalBytes(options, "aad"))
		if err != nil {
			L.RaiseError("crypto.encrypt: %s", err.Error())
		}
		result := L.NewTable()
		result.RawSetString("data", lua.LString(data))
		result.RawSetString("nonce", lua.LString(nonce))
		if tag != nil {
			result.RawSetString("tag", lua.LString(tag))
		}
		L.Push(result)
		return 1
	})
	function(L, module, "decrypt", func(L *lua.LState) int {
		options := luavalue.CheckOptions(L, L.CheckTable(1), "crypto.decrypt", "cipher", "key", "nonce", "data", "aad")
		data, err := Decrypt(options.String("cipher", ""), []byte(options.String("key", "")),
			optionalBytes(options, "nonce"), []byte(options.String("data", "")), optionalBytes(options, "aad"))
		if err != nil {
			L.RaiseError("crypto.decrypt: %s", err.Error())
		}
		pushString(L, string(data))
		return 1
	})
	function(L, module, "sign", func(L *lua.LState) int {
		options := luavalue.CheckOptions(L, L.CheckTable(1), "crypto.sign", "algorithm", "key", "data", "output")
		signature, err := Sign(options.String("algorithm", ""), keyOption(L, options), []byte(options.String("data", "")))
		if err != nil {
			L.RaiseError("crypto.sign: %s", err.Error())
		}
		pushOutput(L, signature, options.String("output", "raw"))
		return 1
	})
	function(L, module, "verify", func(L *lua.LState) int {
		options := luavalue.CheckOptions(L, L.CheckTable(1), "crypto.verify", "algorithm", "key", "data", "signature")
		valid, err := Verify(options.String("algorithm", ""), keyOption(L, options), []byte(options.String("data", "")), []byte(options.String("signature", "")))
		if err != nil {
			L.RaiseError("crypto.verify: %s", err.Error())
		}
		L.Push(lua.LBool(valid))
		return 1
	})
	function(L, module, "generate_key", func(L *lua.LState) int {
		privatePEM, publicPEM, jwk, err := generateKey(L.CheckString(1))
		if err != nil {
			L.RaiseError("crypto.generate_key: %s", err.Error())
		}
		result := L.NewTable()
		result.RawSetString("private_pem", lua.LString(privatePEM))
		result.RawSetString("public_pem", lua.LString(publicPEM))
		result.RawSetString("public_jwk", luavalue.FromGo(L, jwk))
		L.Push(result)
		return 1
	})
	function(L, module, "ecdh", func(L *lua.LState) int {
		options := luavalue.CheckOptions(L, L.CheckTable(1), "crypto.ecdh", "private_key", "public_key", "output")
		secret, err := sharedSecret(options.String("private_key", ""), options.String("public_key", ""))
		if err != nil {
			L.RaiseError("crypto.ecdh: %s", err.Error())
		}
		pushOutput(L, secret, options.String("output", "raw"))
		return 1
	})
	function(L, module, "jwk_thumbprint", func(L *lua.LState) int {
		var fields map[string]string
		if err := luavalue.Into(L.CheckTable(1), &fields); err != nil {
			L.RaiseError("crypto.jwk_thumbprint: %s", err.Error())
		}
		thumbprint, err := JWKThumbprint(fields)
		if err != nil {
			L.RaiseError("crypto.jwk_thumbprint: %s", err.Error())
		}
		L.Push(lua.LString(thumbprint))
		return 1
	})
	return module
}

// keyOption reads `key` as a PEM string or a JWK table.
func keyOption(L *lua.LState, options *luavalue.Options) string {
	if table := options.Get("key"); table.Type() == lua.LTTable {
		encoded, err := luavalue.Encode(table, luavalue.EncodeOptions{})
		if err != nil {
			options.Fail("key", "%s", err.Error())
		}
		return string(encoded)
	}
	return options.String("key", "")
}

func sharedSecret(privateText, publicText string) ([]byte, error) {
	privateKey, err := parseKey(privateText, true)
	if err != nil {
		return nil, err
	}
	publicKey, err := parseKey(publicText, false)
	if err != nil {
		return nil, err
	}
	toPrivate := func(key any) (*ecdh.PrivateKey, error) {
		switch typed := key.(type) {
		case *ecdsa.PrivateKey:
			return typed.ECDH()
		case *ecdh.PrivateKey:
			return typed, nil
		}
		return nil, errors.New("ecdh needs a p256, p384 or x25519 private key")
	}
	toPublic := func(key any) (*ecdh.PublicKey, error) {
		switch typed := key.(type) {
		case *ecdsa.PublicKey:
			return typed.ECDH()
		case *ecdh.PublicKey:
			return typed, nil
		}
		return nil, errors.New("ecdh needs a p256, p384 or x25519 public key")
	}
	private, err := toPrivate(privateKey)
	if err != nil {
		return nil, err
	}
	public, err := toPublic(publicKey)
	if err != nil {
		return nil, err
	}
	return private.ECDH(public)
}
