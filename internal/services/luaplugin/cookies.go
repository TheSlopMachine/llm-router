package luaplugin

import (
	"net/http"
	"strings"
	"sync"
	"time"

	lua "github.com/TheSlopMachine/gopher-lua"
	"github.com/TheSlopMachine/llm-router/internal/services/luaplugin/luavalue"
)

// maxJarCookies bounds one jar.
const maxJarCookies = 3000

// jarCookie is one stored cookie. Domain is lowercase without a leading
// dot. HostOnly cookies match their host exactly.
type jarCookie struct {
	Name     string
	Value    string
	Domain   string
	Path     string
	Expires  time.Time
	Secure   bool
	HTTPOnly bool
	HostOnly bool
}

// cookieJar is the Go side of http.cookie_jar. Requests of client:all may
// use one jar from several goroutines.
type cookieJar struct {
	mutex   sync.Mutex
	cookies []jarCookie
	now     func() time.Time
}

// LuaSize counts the jar against the state memory.
func (jar *cookieJar) LuaSize() int64 {
	jar.mutex.Lock()
	defer jar.mutex.Unlock()
	var size int64
	for _, cookie := range jar.cookies {
		size += int64(len(cookie.Name)+len(cookie.Value)+len(cookie.Domain)+len(cookie.Path)) + 64
	}
	return size
}

func cookieJarFrom(value lua.LValue) (*cookieJar, bool) {
	userdata, ok := value.(*lua.LUserData)
	if !ok {
		return nil, false
	}
	jar, ok := userdata.Value.(*cookieJar)
	return jar, ok
}

func domainMatches(host string, cookie jarCookie) bool {
	if cookie.HostOnly {
		return host == cookie.Domain
	}
	return host == cookie.Domain || strings.HasSuffix(host, "."+cookie.Domain)
}

func pathMatches(requestPath, cookiePath string) bool {
	if cookiePath == "" || cookiePath == "/" {
		return true
	}
	if requestPath == cookiePath {
		return true
	}
	return strings.HasPrefix(requestPath, strings.TrimRight(cookiePath, "/")+"/")
}

// apply adds the matching cookies to a request.
func (jar *cookieJar) apply(request *http.Request) {
	host := strings.ToLower(request.URL.Hostname())
	requestPath := request.URL.Path
	if requestPath == "" {
		requestPath = "/"
	}
	now := jar.now()
	jar.mutex.Lock()
	defer jar.mutex.Unlock()
	var parts []string
	kept := jar.cookies[:0]
	for _, cookie := range jar.cookies {
		if !cookie.Expires.IsZero() && !cookie.Expires.After(now) {
			continue
		}
		kept = append(kept, cookie)
		if !domainMatches(host, cookie) || !pathMatches(requestPath, cookie.Path) {
			continue
		}
		if cookie.Secure && request.URL.Scheme != "https" {
			continue
		}
		parts = append(parts, cookie.Name+"="+cookie.Value)
	}
	jar.cookies = kept
	request.Header.Del("Cookie")
	if len(parts) > 0 {
		request.Header.Set("Cookie", strings.Join(parts, "; "))
	}
}

// store saves the Set-Cookie headers of a response.
func (jar *cookieJar) store(response *http.Response) {
	host := strings.ToLower(response.Request.URL.Hostname())
	now := jar.now()
	for _, parsed := range response.Cookies() {
		cookie := jarCookie{Name: parsed.Name, Value: parsed.Value, Path: parsed.Path, Secure: parsed.Secure, HTTPOnly: parsed.HttpOnly}
		domain := strings.TrimPrefix(strings.ToLower(parsed.Domain), ".")
		switch {
		case domain == "":
			cookie.Domain, cookie.HostOnly = host, true
		case host == domain || strings.HasSuffix(host, "."+domain):
			cookie.Domain = domain
		default:
			continue
		}
		if cookie.Path == "" {
			cookie.Path = "/"
		}
		switch {
		case parsed.MaxAge < 0:
			cookie.Expires = now
		case parsed.MaxAge > 0:
			cookie.Expires = now.Add(time.Duration(parsed.MaxAge) * time.Second)
		case !parsed.Expires.IsZero():
			cookie.Expires = parsed.Expires
		}
		jar.set(cookie)
	}
}

func (jar *cookieJar) set(cookie jarCookie) {
	jar.mutex.Lock()
	defer jar.mutex.Unlock()
	for i, existing := range jar.cookies {
		if existing.Name == cookie.Name && existing.Domain == cookie.Domain && existing.Path == cookie.Path {
			jar.cookies[i] = cookie
			return
		}
	}
	if len(jar.cookies) >= maxJarCookies {
		jar.cookies = jar.cookies[1:]
	}
	jar.cookies = append(jar.cookies, cookie)
}

const cookieJarMetatableKey = "luaplugin.cookie_jar"

func (sb *sandbox) cookieJarValue(jar *cookieJar) lua.LValue {
	L := sb.L
	userdata := L.NewUserData()
	userdata.Value = jar
	metatable, ok := L.G.Registry.RawGetString(cookieJarMetatableKey).(*lua.LTable)
	if !ok {
		metatable = L.NewTable()
		methods := L.NewTable()
		check := func(L *lua.LState) *cookieJar {
			jar, ok := cookieJarFrom(L.Get(1))
			if !ok {
				L.RaiseError("a cookie jar method needs the jar: call it with ':'")
			}
			return jar
		}
		methods.RawSetString("get", L.NewFunction(func(L *lua.LState) int {
			jar := check(L)
			name := L.CheckString(2)
			domain := strings.TrimPrefix(strings.ToLower(L.OptString(3, "")), ".")
			now := jar.now()
			jar.mutex.Lock()
			defer jar.mutex.Unlock()
			for _, cookie := range jar.cookies {
				if cookie.Name != name || (domain != "" && !domainMatches(domain, cookie) && cookie.Domain != domain) {
					continue
				}
				if !cookie.Expires.IsZero() && !cookie.Expires.After(now) {
					continue
				}
				L.Push(lua.LString(cookie.Value))
				return 1
			}
			L.Push(lua.LNil)
			return 1
		}))
		methods.RawSetString("set", L.NewFunction(func(L *lua.LState) int {
			jar := check(L)
			options := luavalue.CheckOptions(L, L.Get(2), "jar:set", "name", "value", "domain", "path", "expires", "secure", "http_only")
			cookie := readJarCookie(options)
			jar.set(cookie)
			return 0
		}))
		methods.RawSetString("export", L.NewFunction(func(L *lua.LState) int {
			jar := check(L)
			jar.mutex.Lock()
			defer jar.mutex.Unlock()
			rows := L.CreateTable(len(jar.cookies), 0)
			for _, cookie := range jar.cookies {
				row := L.NewTable()
				row.RawSetString("name", lua.LString(cookie.Name))
				row.RawSetString("value", lua.LString(cookie.Value))
				domain := cookie.Domain
				if !cookie.HostOnly {
					domain = "." + domain
				}
				row.RawSetString("domain", lua.LString(domain))
				row.RawSetString("path", lua.LString(cookie.Path))
				if !cookie.Expires.IsZero() {
					row.RawSetString("expires", lua.LNumber(cookie.Expires.Unix()))
				}
				row.RawSetString("secure", lua.LBool(cookie.Secure))
				row.RawSetString("http_only", lua.LBool(cookie.HTTPOnly))
				rows.Append(row)
			}
			L.Push(rows)
			return 1
		}))
		methods.RawSetString("clear", L.NewFunction(func(L *lua.LState) int {
			jar := check(L)
			jar.mutex.Lock()
			jar.cookies = nil
			jar.mutex.Unlock()
			return 0
		}))
		metatable.RawSetString("__index", methods)
		metatable.RawSetString("__metatable", lua.LFalse)
		L.G.Registry.RawSetString(cookieJarMetatableKey, metatable)
	}
	userdata.Metatable = metatable
	return userdata
}

func readJarCookie(options *luavalue.Options) jarCookie {
	cookie := jarCookie{
		Name:     options.String("name", ""),
		Value:    options.String("value", ""),
		Path:     options.String("path", "/"),
		Secure:   options.Bool("secure", false),
		HTTPOnly: options.Bool("http_only", false),
	}
	if cookie.Name == "" {
		options.Fail("name", "is required")
	}
	domain := strings.ToLower(options.String("domain", ""))
	if domain == "" {
		options.Fail("domain", "is required")
	}
	cookie.HostOnly = !strings.HasPrefix(domain, ".")
	cookie.Domain = strings.TrimPrefix(domain, ".")
	if options.Has("expires") {
		cookie.Expires = time.Unix(int64(options.Number("expires", 0, 0, 1e12)), 0)
	}
	return cookie
}

// statusTexts overrides net/http for codes it leaves empty.
var statusTexts = map[int]string{499: "Client Closed Request", 529: "Site Overloaded"}

// openHTTPModule builds require("http").
func (sb *sandbox) openHTTPModule() lua.LValue {
	L := sb.L
	module := L.NewTable()
	module.RawSetString("cookie_jar", L.NewFunction(func(L *lua.LState) int {
		jar := &cookieJar{now: sb.clock.Now}
		if exported, ok := L.Get(1).(*lua.LTable); ok {
			for i := 1; i <= exported.Len(); i++ {
				options := luavalue.CheckOptions(L, exported.RawGetInt(i), "http.cookie_jar", "name", "value", "domain", "path", "expires", "secure", "http_only")
				jar.set(readJarCookie(options))
			}
		} else if L.Get(1) != lua.LNil {
			L.ArgError(1, "must be a table from jar:export() or nil")
		}
		L.Push(sb.cookieJarValue(jar))
		return 1
	}))
	module.RawSetString("status_text", L.NewFunction(func(L *lua.LState) int {
		code := L.CheckInt(1)
		text := http.StatusText(code)
		if override, ok := statusTexts[code]; ok {
			text = override
		}
		L.Push(lua.LString(text))
		return 1
	}))
	return module
}
