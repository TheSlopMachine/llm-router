package stdlib

import (
	"context"
	"testing"
	"time"

	lua "github.com/TheSlopMachine/gopher-lua"
	"github.com/TheSlopMachine/llm-router/internal/services/luaplugin/luaerror"
	"github.com/TheSlopMachine/llm-router/internal/services/luaplugin/lualib"
)

type frozenClock struct{ at time.Time }

func (c *frozenClock) Now() time.Time           { return c.at }
func (c *frozenClock) Monotonic() time.Duration { return 0 }
func (c *frozenClock) Sleep(ctx context.Context, duration time.Duration) error {
	c.at = c.at.Add(duration)
	return ctx.Err()
}

func newState(t *testing.T) *lua.LState {
	t.Helper()
	L := lua.NewState(lualib.StateOptions(64 << 20))
	for _, open := range []struct {
		name     string
		function lua.LGFunction
	}{
		{lua.BaseLibName, lua.OpenBase},
		{lua.TabLibName, lua.OpenTable},
		{lua.StringLibName, lua.OpenString},
		{lua.MathLibName, lua.OpenMath},
	} {
		L.Push(L.NewFunction(open.function))
		L.Push(lua.LString(open.name))
		L.Call(1, 0)
	}
	lualib.Install(L)
	clock := &frozenClock{at: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)}
	for name, opener := range Modules(Environment{Clock: clock}) {
		L.SetGlobal(name, opener(L))
	}
	L.SetGlobal("errors", luaerror.Open(L, clock.Now))
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	t.Cleanup(cancel)
	L.SetContext(ctx)
	t.Cleanup(L.Close)
	return L
}

func TestModules(t *testing.T) {
	L := newState(t)
	checks := map[string]string{
		"json order": `
			local value = json.decode('{"b":1,"a":[1,null,3],"c":{}}')
			assert(json.encode(value) == '{"b":1,"a":[1,null,3],"c":{}}', json.encode(value))
			assert(#value.a == 3 and value.a[2] == json.null)`,
		"json shapes": `
			assert(json.encode({}) == "{}")
			assert(json.encode(json.array({})) == "[]")
			assert(json.encode({1, 2}) == "[1,2]")
			assert(json.encode({ x = 1.5, n = json.null }) == '{"x":1.5,"n":null}' or json.encode({ x = 1.5, n = json.null }) == '{"n":null,"x":1.5}')
			assert(json.encode({ b = 1, a = 2 }, { sort_keys = true }) == '{"a":2,"b":1}')
			assert(json.decode("null") == nil)
			assert(json.decode('"\\u00e9\\ud83d\\ude00"') == "\195\169\240\159\152\128")
			assert(not pcall(json.encode, { 1, nil, 3 }))
			local cycle = {} cycle.self = cycle
			assert(not pcall(json.encode, cycle))`,
		"json merge": `
			local merged = json.merge({ a = 1, b = { c = 2, d = 3 } }, { b = { c = json.null, e = 4 }, f = 5 })
			assert(merged.a == 1 and merged.b.c == nil and merged.b.d == 3 and merged.b.e == 4 and merged.f == 5)`,
		"text": `
			assert(text.trim("  x ") == "x")
			local parts = text.split("a,b,,c", ",", { plain = true })
			assert(#parts == 4 and parts[3] == "")
			local limited = text.split("a1b22c", "%d+", { limit = 2 })
			assert(#limited == 2 and limited[2] == "b22c")
			assert(text.join({ "a", "b" }, "-") == "a-b")
			assert(text.starts_with("hello", "he") and text.ends_with("hello", "lo") and text.contains("hello", "ll"))
			local lines = {} for line in text.lines("a\r\nb\nc") do lines[#lines + 1] = line end
			assert(#lines == 3 and lines[1] == "a")
			assert(text.pad_left("7", 3, "0") == "007" and text.pad_right("a", 3) == "a  ")
			assert(text.truncate("h\195\169llo", 2) == "h")
			assert(text.template("hi {name}", { name = "x" }) == "hi x")
			assert(not pcall(text.template, "{missing}", {}))
			assert(text.slug("Hello, World 2") == "hello-world-2")
			assert(#text.random(16) == 16)
			local buffer = text.buffer() buffer:add("a", 1):add_line("b") assert(buffer:result() == "a1b\n" and buffer:length() == 4)`,
		"bit": `
			assert(bit.band(0xff, 0x0f) == 15 and bit.bor(1, 2, 4) == 7 and bit.bxor(3, 1) == 2)
			assert(bit.bnot(0) == -1 and bit.lshift(1, 31) == -2147483648 and bit.rshift(-1, 28) == 15)
			assert(bit.arshift(-16, 2) == -4 and bit.rol(1, 1) == 2 and bit.ror(1, 1) == -2147483648)
			assert(bit.bswap(0x12345678) == 0x78563412 and bit.tobit(2^32 + 1) == 1)
			assert(bit.tohex(255) == "000000ff" and bit.tohex(255, -2) == "FF")`,
		"regex": `
			local pattern = regex.compile("try again in ([\\d.hms]+)")
			assert(pattern:match("Please try again in 2m3s now") == "2m3s")
			assert(pattern:test("try again in 1s") and not pattern:test("nope"))
			local named = regex.compile("(?P<key>\\w+)=(?P<value>\\w+)"):find("a=b")
			assert(named.start == 1 and named.stop == 3 and named.named.key == "a" and named.groups[2] == "b")
			assert(#regex.compile("\\d"):find_all("a1b2c3") == 3)
			assert(regex.compile("(\\w)(\\d)"):replace("a1 b2", "$2$1") == "1a 2b")
			assert(regex.compile("\\d"):replace("a1b2", function(m) return "<" .. m.text .. ">" end) == "a<1>b<2>")
			assert(#regex.compile(",\\s*"):split("a, b,c") == 3)
			assert(regex.compile("abc", { case_insensitive = true }):test("ABC"))`,
		"time": `
			assert(time.now() == 1767323045)
			assert(time.parse("2026-01-02T03:04:05Z") == 1767323045)
			assert(time.format(1767323045) == "2026-01-02T03:04:05Z")
			assert(time.format(1767323045, "http") == "Fri, 02 Jan 2026 03:04:05 GMT")
			assert(time.parse("Fri, 02 Jan 2026 03:04:05 GMT", "http") == 1767323045)
			assert(time.duration("2m59.56s") == 179.56 and time.duration("7d") == 604800 and time.duration("bad") == nil)
			assert(time.format_duration(3723) == "1h2m3s")
			time.sleep("1s") assert(time.now() == 1767323046)`,
		"encoding": `
			assert(encoding.base64.encode("hi?") == "aGk/" and encoding.base64.encode("hi?", { url = true }) == "aGk_")
			assert(encoding.base64.decode("aGk_") == "hi?" and encoding.base64.decode("aGk/") == "hi?")
			assert(encoding.hex.encode("\1\255") == "01ff" and encoding.hex.decode("01ff") == "\1\255")
			assert(encoding.url.encode("a b&c") == "a+b%26c" and encoding.url.decode("a+b%26c") == "a b&c")
			local parsed = encoding.url.parse("https://u:p@h.example:8443/p?x=1&y=2&y=3#f")
			assert(parsed.host == "h.example" and parsed.port == 8443 and parsed.query.x == "1" and #parsed.query.y == 2 and parsed.user == "u")
			assert(encoding.url.build({ host = "h.example", path = "/v1", query = { a = "b" } }) == "https://h.example/v1?a=b")
			assert(encoding.url.join("https://h.example/a/b", "../c") == "https://h.example/c")
			assert(encoding.form.decode(encoding.form.encode({ a = "1 2" })).a == "1 2")
			assert(encoding.utf8.length("h\195\169") == 2 and encoding.utf8.sub("h\195\169llo", 2, 3) == "\195\169l")
			assert(encoding.utf8.valid("\255") == false and encoding.utf8.sanitize("a\255", "?") == "a?")
			local bytes = encoding.bytes(string.rep("a", 300000)) assert(#bytes == 300000)
			assert(encoding.from_bytes({ 104, 105 }) == "hi")
			local packed = encoding.binary.pack(">I4s1z", 258, "ab", "c")
			local number, text, zero, next = encoding.binary.unpack(">I4s1z", packed)
			assert(number == 258 and text == "ab" and zero == "c" and next == #packed + 1)
			assert(encoding.binary.unpack("<i2", "\255\255") == -1)
			for _, name in ipairs({ "gzip", "deflate", "zlib", "brotli", "zstd" }) do
				local data = string.rep("abc", 1000)
				assert(encoding[name].decompress(encoding[name].compress(data)) == data, name)
			end
			local rows = encoding.csv.decode("a,b\n1,2\n", { header = true })
			assert(rows[1].a == "1" and rows[1].b == "2")
			assert(encoding.csv.encode({ { "x", "y,z" } }) == 'x,"y,z"\n')`,
		"crypto": `
			assert(crypto.sha256("abc", "hex") == "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad")
			assert(crypto.hash("sha3-256", "", "hex") == "a7ffc6f8bf1ed76651c14756a061d662f580ff4de43b49fa82d80a4b80f8434a")
			assert(crypto.hash("crc32", "hello", "hex") == "3610a686")
			assert(crypto.hmac("sha256", "key", "The quick brown fox jumps over the lazy dog", "hex") == "f7bc83f430538424b13298e6aa6fb143ef4d59a14946175997479dbc2d1a3cd8")
			assert(crypto.pbkdf2 { password = "password", salt = "salt", iterations = 1, length = 20, hash = "sha1", output = "hex" } == "0c60c80f961f0e71f3a9b524af6012062fe037a6")
			assert(#crypto.random(32) == 32 and #crypto.random(8, "hex") == 16)
			assert(crypto.uuid5("6ba7b810-9dad-11d1-80b4-00c04fd430c8", "www.example.com") == "2ed6657d-e927-568b-95e1-2665a8aea6a2")
			assert(#crypto.uuid() == 36 and #crypto.uuid7() == 36)
			assert(crypto.equal("a", "a") and not crypto.equal("a", "b"))
			for _, cipher in ipairs({ "aes-128-gcm", "aes-256-gcm", "chacha20-poly1305", "xchacha20-poly1305", "aes-128-cbc", "aes-256-ctr" }) do
				local key = crypto.random(cipher:find("128") and 16 or 32)
				local sealed = crypto.encrypt { cipher = cipher, key = key, data = "secret", aad = cipher:find("gcm") and "x" or nil }
				local opened = crypto.decrypt { cipher = cipher, key = key, nonce = sealed.nonce, data = sealed.data, aad = cipher:find("gcm") and "x" or nil }
				assert(opened == "secret", cipher)
			end
			for _, pair in ipairs({ { "p256", "es256" }, { "ed25519", "ed25519" }, { "rsa-2048", "rs256" }, { "rsa-2048", "ps256" } }) do
				local key = crypto.generate_key(pair[1])
				local signature = crypto.sign { algorithm = pair[2], key = key.private_pem, data = "payload" }
				assert(crypto.verify { algorithm = pair[2], key = key.public_pem, data = "payload", signature = signature }, pair[2])
				assert(not crypto.verify { algorithm = pair[2], key = key.public_pem, data = "other", signature = signature })
				assert(#crypto.jwk_thumbprint(key.public_jwk) == 43)
			end
			local a, b = crypto.generate_key("x25519"), crypto.generate_key("x25519")
			assert(crypto.ecdh { private_key = a.private_pem, public_key = b.public_pem } == crypto.ecdh { private_key = b.private_pem, public_key = a.public_pem })`,
		"jwt": `
			local now = time.now()
			local token = jwt.sign({ sub = "x", exp = now + 60 }, { algorithm = "hs256", key = "secret" })
			assert(jwt.decode(token).claims.sub == "x" and jwt.decode(token).claims.iat == now)
			assert(jwt.verify(token, { key = "secret", algorithms = { "hs256" } }).sub == "x")
			local claims, failure = errors.try(jwt.verify, token, { key = "wrong", algorithms = { "hs256" } })
			assert(claims == nil and errors.is(failure, "authentication_error"))
			assert(jwt.expires_in(token) == 60)
			local key = crypto.generate_key("p256")
			local signed = jwt.sign({ sub = "y" }, { algorithm = "es256", key = key.private_pem, key_id = "k1" })
			assert(jwt.verify(signed, { key = key.public_jwk, algorithms = { "es256" } }).sub == "y")`,
		"aws": `
			local headers = aws.sign_v4 { method = "GET", url = "https://example.amazonaws.com/", region = "us-east-1", service = "service",
				access_key = "AKIDEXAMPLE", secret_key = "wJalrXUtnFEMI/K7MDENG+bPxRfiCYEXAMPLEKEY", time = 1440938160 }
			assert(headers.authorization == "AWS4-HMAC-SHA256 Credential=AKIDEXAMPLE/20150830/us-east-1/service/aws4_request, SignedHeaders=host;x-amz-date, Signature=5fa00fa31553b73ebf1942676e86291e8372ff2a2260956d9b8aae1d763fbf31", headers.authorization)
			local frame = aws.event_stream.encode { headers = { [":event-type"] = "chunk" }, payload = '{"a":1}' }
			local frames = aws.event_stream.decode(frame .. frame)
			assert(#frames == 2 and frames[1].headers[":event-type"] == "chunk" and frames[2]:json().a == 1)
			local broken = frame:sub(1, -2) .. "\0"
			assert(not pcall(aws.event_stream.decode, broken))`,
	}
	for name, source := range checks {
		if err := L.DoString(source); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}
