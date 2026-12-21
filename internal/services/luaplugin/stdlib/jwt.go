package stdlib

import (
	"crypto/hmac"
	"encoding/base64"
	"encoding/json"
	"strings"
	"time"

	lua "github.com/TheSlopMachine/gopher-lua"
	"github.com/TheSlopMachine/llm-router/internal/services/luaplugin/luaerror"
	"github.com/TheSlopMachine/llm-router/internal/services/luaplugin/luavalue"
)

var jwtAlgorithms = map[string]string{
	"hs256": "HS256", "hs384": "HS384", "hs512": "HS512",
	"rs256": "RS256", "rs384": "RS384", "rs512": "RS512",
	"ps256": "PS256", "ps512": "PS512",
	"es256": "ES256", "es384": "ES384", "ed25519": "EdDSA",
}

func jwtAlgorithmName(header string) string {
	for name, value := range jwtAlgorithms {
		if value == header {
			return name
		}
	}
	return ""
}

func decodeSegment(segment string) ([]byte, error) {
	return base64.RawURLEncoding.DecodeString(strings.TrimRight(segment, "="))
}

// JWTParts splits and decodes a token without verifying it.
func JWTParts(token string) (header, claims map[string]any, signature []byte, signed string, err error) {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return nil, nil, nil, "", errInvalidToken
	}
	headerBytes, err := decodeSegment(parts[0])
	if err != nil {
		return nil, nil, nil, "", errInvalidToken
	}
	claimBytes, err := decodeSegment(parts[1])
	if err != nil {
		return nil, nil, nil, "", errInvalidToken
	}
	signature, err = decodeSegment(parts[2])
	if err != nil {
		return nil, nil, nil, "", errInvalidToken
	}
	if json.Unmarshal(headerBytes, &header) != nil || json.Unmarshal(claimBytes, &claims) != nil {
		return nil, nil, nil, "", errInvalidToken
	}
	return header, claims, signature, parts[0] + "." + parts[1], nil
}

type tokenError string

func (e tokenError) Error() string { return string(e) }

const errInvalidToken = tokenError("not a JSON Web Token")

func signJWT(algorithm, key string, signed []byte) ([]byte, error) {
	if strings.HasPrefix(algorithm, "hs") {
		mac := hmac.New(hashConstructors["sha"+algorithm[2:]], []byte(key))
		mac.Write(signed)
		return mac.Sum(nil), nil
	}
	return Sign(algorithm, key, signed)
}

// OpenJWT builds the jwt module.
func OpenJWT(L *lua.LState, clock Clock) *lua.LTable {
	module := L.NewTable()
	function(L, module, "decode", func(L *lua.LState) int {
		header, claims, signature, _, err := JWTParts(L.CheckString(1))
		if err != nil {
			L.RaiseError("jwt.decode: %s", err.Error())
		}
		result := L.NewTable()
		result.RawSetString("header", luavalue.FromGo(L, header))
		result.RawSetString("claims", luavalue.FromGo(L, claims))
		result.RawSetString("signature", lua.LString(signature))
		L.Push(result)
		return 1
	})
	function(L, module, "sign", func(L *lua.LState) int {
		claims, err := luavalue.ToMap(L.CheckTable(1))
		if err != nil {
			L.RaiseError("jwt.sign: claims: %s", err.Error())
		}
		options := luavalue.CheckOptions(L, L.Get(2), "jwt.sign", "algorithm", "key", "key_id", "header")
		algorithm := options.String("algorithm", "hs256")
		headerName, ok := jwtAlgorithms[algorithm]
		if !ok {
			options.Fail("algorithm", "is unknown: %q", algorithm)
		}
		header := map[string]any{}
		if extra := options.TableField("header"); extra != nil {
			header, err = luavalue.ToMap(extra)
			if err != nil {
				options.Fail("header", "%s", err.Error())
			}
		}
		header["alg"] = headerName
		header["typ"] = "JWT"
		if keyID := options.String("key_id", ""); keyID != "" {
			header["kid"] = keyID
		}
		if _, ok := claims["iat"]; !ok {
			claims["iat"] = clock.Now().Unix()
		}
		headerJSON, _ := json.Marshal(header)
		claimsJSON, _ := json.Marshal(claims)
		signed := base64URL(headerJSON) + "." + base64URL(claimsJSON)
		signature, err := signJWT(algorithm, keyOption(L, options), []byte(signed))
		if err != nil {
			L.RaiseError("jwt.sign: %s", err.Error())
		}
		L.Push(lua.LString(signed + "." + base64URL(signature)))
		return 1
	})
	function(L, module, "verify", func(L *lua.LState) int {
		token := L.CheckString(1)
		options := luavalue.CheckOptions(L, L.Get(2), "jwt.verify", "key", "algorithms", "audience", "issuer", "leeway")
		reject := func(message string) {
			luaerror.Raise(L, luaerror.New(luaerror.CodeAuthentication, message))
		}
		header, claims, signature, signed, err := JWTParts(token)
		if err != nil {
			reject(err.Error())
		}
		headerAlgorithm, _ := header["alg"].(string)
		algorithm := jwtAlgorithmName(headerAlgorithm)
		allowed := options.StringList("algorithms")
		if len(allowed) == 0 {
			allowed = []string{"hs256", "rs256", "es256", "ed25519"}
		}
		permitted := false
		for _, name := range allowed {
			if name == algorithm {
				permitted = true
			}
		}
		if algorithm == "" || !permitted {
			reject("token algorithm is not allowed")
		}
		key := keyOption(L, options)
		if strings.HasPrefix(algorithm, "hs") {
			expected, _ := signJWT(algorithm, key, []byte(signed))
			if !hmac.Equal(expected, signature) {
				reject("token signature is invalid")
			}
		} else if valid, err := Verify(algorithm, key, []byte(signed), signature); err != nil || !valid {
			reject("token signature is invalid")
		}
		leeway := options.Duration("leeway", 0, 0, 24*time.Hour).Seconds()
		now := float64(clock.Now().Unix())
		if exp, ok := claims["exp"].(float64); ok && now > exp+leeway {
			reject("token has expired")
		}
		if nbf, ok := claims["nbf"].(float64); ok && now+leeway < nbf {
			reject("token is not valid yet")
		}
		if issuer := options.String("issuer", ""); issuer != "" && claims["iss"] != issuer {
			reject("token issuer does not match")
		}
		if audience := options.String("audience", ""); audience != "" && !audienceMatches(claims["aud"], audience) {
			reject("token audience does not match")
		}
		L.Push(luavalue.FromGo(L, claims))
		return 1
	})
	function(L, module, "expires_in", func(L *lua.LState) int {
		_, claims, _, _, err := JWTParts(L.CheckString(1))
		if err != nil {
			L.Push(lua.LNil)
			return 1
		}
		exp, ok := claims["exp"].(float64)
		if !ok {
			L.Push(lua.LNil)
			return 1
		}
		L.Push(lua.LNumber(exp - float64(clock.Now().Unix())))
		return 1
	})
	return module
}

func audienceMatches(value any, audience string) bool {
	switch typed := value.(type) {
	case string:
		return typed == audience
	case []any:
		for _, item := range typed {
			if item == audience {
				return true
			}
		}
	}
	return false
}
