package luaplugin

import (
	"context"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"path"
	"sort"
	"strings"
	"time"

	lua "github.com/TheSlopMachine/gopher-lua"
	"github.com/TheSlopMachine/llm-router/internal/services/blobstore"
	"github.com/TheSlopMachine/llm-router/internal/services/luaplugin/luaerror"
	"github.com/TheSlopMachine/llm-router/internal/services/luaplugin/luavalue"
)

const (
	blobMetatableKey        = "luaplugin.blob"
	defaultBlobReadMaxBytes = 8 << 20
	defaultMaxUploadBytes   = int64(32 << 20)
	maxBlobFetchTimeout     = 15 * time.Minute
)

// blobHandle is the lightweight userdata Lua receives for an uploaded or
// fetched binary object. Bytes remain in blobstore, outside Lua heap memory.
type blobHandle struct {
	blob *blobstore.Blob
}

// LuaSize reports zero because blob contents live outside the Lua heap.
func (h *blobHandle) LuaSize() int64 { return 0 }

func (inv *invocation) ensureBlobScope() (*blobstore.Scope, error) {
	if inv.blobScope != nil {
		return inv.blobScope, nil
	}
	inv.service.wiringMu.RLock()
	store := inv.service.blobStore
	inv.service.wiringMu.RUnlock()
	if store == nil {
		return nil, errors.New("blob storage is not available in this router")
	}
	parent := blobstore.ScopeFromContext(inv.ctx)
	scope := store.NewScope(parent)
	inv.blobScope = scope
	inv.onClose(scope.Close)
	return scope, nil
}

func (inv *invocation) ownsBlob(blob *blobstore.Blob) bool {
	if blob == nil {
		return false
	}
	if inv.blobScope != nil && inv.blobScope.Owns(blob) {
		return true
	}
	if parent := blobstore.ScopeFromContext(inv.ctx); parent != nil && parent.Owns(blob) {
		return true
	}
	return false
}

func (inv *invocation) blobFromValue(L *lua.LState, value lua.LValue) (*blobstore.Blob, bool) {
	userdata, ok := value.(*lua.LUserData)
	if !ok {
		return nil, false
	}
	handle, ok := userdata.Value.(*blobHandle)
	if !ok || handle == nil || handle.blob == nil {
		return nil, false
	}
	if !inv.ownsBlob(handle.blob) {
		L.RaiseError("blob belongs to another request")
		return nil, false
	}
	return handle.blob, true
}

func checkBlob(L *lua.LState) *blobHandle {
	if userdata, ok := L.Get(1).(*lua.LUserData); ok {
		if handle, ok := userdata.Value.(*blobHandle); ok && handle != nil && handle.blob != nil {
			return handle
		}
	}
	L.RaiseError("a blob method needs the blob: call it with ':'")
	return nil
}

func (inv *invocation) blobValue(blob *blobstore.Blob) lua.LValue {
	L := inv.sb.L
	handle := &blobHandle{blob: blob}
	userdata := L.NewUserData()
	userdata.Value = handle
	metatable, ok := L.G.Registry.RawGetString(blobMetatableKey).(*lua.LTable)
	if !ok {
		metatable = L.NewTable()
		methods := L.NewTable()
		methods.RawSetString("hash", L.NewFunction(func(L *lua.LState) int {
			h := checkBlob(L)
			algorithm := L.CheckString(2)
			output := "hex"
			if L.GetTop() >= 3 && L.Get(3) != lua.LNil {
				output = strings.ToLower(L.CheckString(3))
			}
			digest, err := h.blob.Hash(algorithm)
			if err != nil {
				luaerror.Raise(L, luaerror.New(luaerror.CodeInvalidRequest, err.Error()))
			}
			switch output {
			case "hex":
				L.Push(lua.LString(hex.EncodeToString(digest)))
			case "raw":
				L.Push(lua.LString(string(digest)))
			case "base64":
				L.Push(lua.LString(base64.StdEncoding.EncodeToString(digest)))
			default:
				L.ArgError(3, "output must be \"hex\", \"raw\" or \"base64\"")
			}
			return 1
		}))
		methods.RawSetString("read", L.NewFunction(func(L *lua.LState) int {
			h := checkBlob(L)
			options := luavalue.CheckOptions(L, L.Get(2), "blob:read", "max_bytes")
			maxBytes := options.Size("max_bytes", defaultBlobReadMaxBytes, 1, maxMaxBody)
			if h.blob.Size() > maxBytes {
				luaerror.Raise(L, luaerror.New(luaerror.CodeInvalidRequest, fmt.Sprintf("blob exceeds max_bytes (%d > %d)", h.blob.Size(), maxBytes)))
			}
			L.CheckAllocation(h.blob.Size())
			data, err := h.blob.ReadBytes(maxBytes)
			if err != nil {
				luaerror.Raise(L, luaerror.New(luaerror.CodeInvalidRequest, err.Error()))
			}
			L.Push(lua.LString(string(data)))
			return 1
		}))
		methods.RawSetString("data_url", L.NewFunction(func(L *lua.LState) int {
			h := checkBlob(L)
			options := luavalue.CheckOptions(L, L.Get(2), "blob:data_url", "max_bytes")
			maxBytes := options.Size("max_bytes", defaultBlobReadMaxBytes, 1, maxMaxBody)
			if h.blob.Size() > maxBytes {
				luaerror.Raise(L, luaerror.New(luaerror.CodeInvalidRequest, fmt.Sprintf("blob exceeds max_bytes (%d > %d)", h.blob.Size(), maxBytes)))
			}
			encodedSize := ((h.blob.Size() + 2) / 3) * 4
			L.CheckAllocation(encodedSize + int64(len(h.blob.MIME())+16))
			data, err := h.blob.ReadBytes(maxBytes)
			if err != nil {
				luaerror.Raise(L, luaerror.New(luaerror.CodeInvalidRequest, err.Error()))
			}
			L.Push(lua.LString("data:" + h.blob.MIME() + ";base64," + base64.StdEncoding.EncodeToString(data)))
			return 1
		}))
		methods.RawSetString("release", L.NewFunction(func(L *lua.LState) int {
			h := checkBlob(L)
			h.blob.Release()
			return 0
		}))
		metatable.RawSetString("__index", L.NewFunction(func(L *lua.LState) int {
			h := checkBlob(L)
			switch L.CheckString(2) {
			case "id":
				L.Push(lua.LString(h.blob.ID()))
			case "size":
				L.Push(lua.LNumber(h.blob.Size()))
			case "mime_type":
				L.Push(lua.LString(h.blob.MIME()))
			case "filename":
				L.Push(lua.LString(h.blob.Filename()))
			case "sha256":
				L.Push(lua.LString(h.blob.SHA256()))
			default:
				L.Push(methods.RawGet(L.Get(2)))
			}
			return 1
		}))
		metatable.RawSetString("__metatable", lua.LFalse)
		L.G.Registry.RawSetString(blobMetatableKey, metatable)
	}
	userdata.Metatable = metatable
	return userdata
}

func (inv *invocation) effectiveMaxUploadBytes() int64 {
	inv.service.wiringMu.RLock()
	fn := inv.service.maxUploadBytes
	inv.service.wiringMu.RUnlock()
	if fn != nil {
		if limit, err := fn(inv.ctx); err == nil && limit > 0 {
			return limit
		}
	}
	return defaultMaxUploadBytes
}

func (inv *invocation) remoteURLsEnabled() bool {
	inv.service.wiringMu.RLock()
	fn := inv.service.fetchRemoteURLs
	inv.service.wiringMu.RUnlock()
	if fn == nil {
		return false
	}
	enabled, err := fn(inv.ctx)
	return err == nil && enabled
}

func (inv *invocation) blobsValue() lua.LValue {
	L := inv.sb.L
	table := L.NewTable()
	table.RawSetString("from_data_url", L.NewFunction(func(L *lua.LState) int {
		dataURL := L.CheckString(2)
		options := luavalue.CheckOptions(L, L.Get(3), "ctx.blobs:from_data_url", "filename", "max_bytes")
		scope, err := inv.ensureBlobScope()
		if err != nil {
			luaerror.Raise(L, luaerror.New(luaerror.CodeUnavailable, err.Error()))
		}
		limit := inv.effectiveMaxUploadBytes()
		if options.Has("max_bytes") {
			requested := options.Size("max_bytes", limit, 1, limit)
			if requested < limit {
				limit = requested
			}
		}
		blob, err := scope.PutDataURL(dataURL, blobstore.PutOptions{
			Filename: options.String("filename", ""),
			MaxBytes: limit,
		})
		if err != nil {
			luaerror.Raise(L, luaerror.New(luaerror.CodeInvalidRequest, err.Error()))
		}
		L.Push(inv.blobValue(blob))
		return 1
	}))
	table.RawSetString("fetch", L.NewFunction(func(L *lua.LState) int {
		rawURL := L.CheckString(2)
		options := luavalue.CheckOptions(L, L.Get(3), "ctx.blobs:fetch", "max_bytes", "timeout", "proxy", "filename")
		if !inv.remoteURLsEnabled() {
			luaerror.Raise(L, luaerror.New(luaerror.CodeInvalidRequest, "remote URL downloads are disabled in router settings"))
		}
		scope, err := inv.ensureBlobScope()
		if err != nil {
			luaerror.Raise(L, luaerror.New(luaerror.CodeUnavailable, err.Error()))
		}
		limit := inv.effectiveMaxUploadBytes()
		if options.Has("max_bytes") {
			limit = options.Size("max_bytes", limit, 1, limit)
		}
		timeout := options.Duration("timeout", defaultHTTPTimeout, minHTTPTimeout, maxBlobFetchTimeout)
		reqOpts := defaultRequestOptions()
		reqOpts.timeout = timeout
		reqOpts.stream = true
		if options.Has("proxy") {
			reqOpts.proxy = inv.readProxyChoice(L, options.Get("proxy"), "ctx.blobs:fetch")
		}
		guard := newSSRFGuard([]string{"*"})
		client := &httpClient{inv: inv, defaults: reqOpts, guard: guard, transport: inv.newTransport(guard)}
		parsedURL, err := guard.checkURL(rawURL)
		if err != nil {
			luaerror.Raise(L, luaerror.New(luaerror.CodeInvalidRequest, "remote URL blocked: "+err.Error()))
		}
		req, err := http.NewRequestWithContext(inv.ctx, http.MethodGet, parsedURL.String(), nil)
		if err != nil {
			luaerror.Raise(L, luaerror.New(luaerror.CodeInvalidRequest, "invalid remote URL: "+err.Error()))
		}
		resp, _, direct, _, err := client.send(prepared{request: req, options: reqOpts})
		if err != nil {
			luaerror.Raise(L, client.transportError(err, direct))
		}
		defer resp.Body.Close()
		if resp.StatusCode < 200 || resp.StatusCode > 299 {
			code := luaerror.CodeUpstream
			if resp.StatusCode >= 400 && resp.StatusCode < 500 {
				code = luaerror.CodeInvalidRequest
			}
			luaerror.Raise(L, luaerror.New(code, fmt.Sprintf("remote URL returned status %d", resp.StatusCode)))
		}
		filename := options.String("filename", "")
		if filename == "" && resp.Request != nil && resp.Request.URL != nil {
			base := path.Base(resp.Request.URL.Path)
			if base != "" && base != "/" && base != "." {
				filename = base
			}
		}
		mimeType := strings.TrimSpace(resp.Header.Get("Content-Type"))
		if semicolon := strings.IndexByte(mimeType, ';'); semicolon >= 0 {
			mimeType = strings.TrimSpace(mimeType[:semicolon])
		}
		if mimeType == "" {
			mimeType = "application/octet-stream"
		}
		blob, err := scope.Put(resp.Body, blobstore.PutOptions{
			MIME:     mimeType,
			Filename: filename,
			MaxBytes: limit,
		})
		if err != nil {
			if errors.Is(err, blobstore.ErrTooLarge) {
				luaerror.Raise(L, luaerror.New(luaerror.CodeInvalidRequest, fmt.Sprintf("remote URL exceeds size limit (%d bytes)", limit)))
			}
			if errors.Is(err, blobstore.ErrEmpty) {
				luaerror.Raise(L, luaerror.New(luaerror.CodeInvalidRequest, "remote URL returned an empty body"))
			}
			if inv.ctx.Err() != nil {
				if errors.Is(inv.ctx.Err(), context.DeadlineExceeded) {
					luaerror.Raise(L, luaerror.New(luaerror.CodeTimeout, "remote URL download ran out of time"))
				}
				luaerror.Raise(L, luaerror.Cancelled())
			}
			luaerror.Raise(L, luaerror.New(luaerror.CodeUpstream, "remote URL download failed: "+err.Error()))
		}
		L.Push(inv.blobValue(blob))
		return 1
	}))
	return luavalue.Freeze(L, table, "ctx.blobs")
}

// pushWithBlobs converts a Go map/slice tree into Lua values while turning
// embedded *blobHandle entries into userdata handles.
func (inv *invocation) pushWithBlobs(value any) lua.LValue {
	L := inv.sb.L
	switch typed := value.(type) {
	case *blobHandle:
		if typed == nil || typed.blob == nil {
			return lua.LNil
		}
		return inv.blobValue(typed.blob)
	case map[string]any:
		table := L.CreateTable(0, len(typed))
		keys := make([]string, 0, len(typed))
		for key := range typed {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		for _, key := range keys {
			table.RawSetString(key, inv.pushWithBlobs(typed[key]))
		}
		return table
	case []any:
		table := L.CreateTable(len(typed), 0)
		for i, item := range typed {
			converted := inv.pushWithBlobs(item)
			if converted == lua.LNil {
				converted = luavalue.NullValue(L)
			}
			table.RawSetInt(i+1, converted)
		}
		if len(typed) == 0 {
			luavalue.SetShape(L, table, luavalue.ShapeArray)
		}
		return table
	default:
		return luavalue.FromGo(L, value)
	}
}

func (inv *invocation) convertChatMediaToBlobs(body map[string]any) error {
	rawMessages, _ := body["messages"].([]any)
	if len(rawMessages) == 0 {
		return nil
	}
	scope, err := inv.ensureBlobScope()
	if err != nil {
		return err
	}
	limit := inv.effectiveMaxUploadBytes()
	for _, rawMessage := range rawMessages {
		message, ok := rawMessage.(map[string]any)
		if !ok {
			continue
		}
		parts, ok := message["content"].([]any)
		if !ok {
			continue
		}
		for _, rawPart := range parts {
			part, ok := rawPart.(map[string]any)
			if !ok {
				continue
			}
			switch part["type"] {
			case "image_url":
				image, _ := part["image_url"].(map[string]any)
				if image == nil {
					continue
				}
				if rawURL, ok := image["url"].(string); ok && strings.HasPrefix(rawURL, "data:") {
					blob, err := scope.PutDataURL(rawURL, blobstore.PutOptions{MaxBytes: limit})
					if err != nil {
						return fmt.Errorf("image_url: %w", err)
					}
					delete(image, "url")
					part["blob"] = &blobHandle{blob: blob}
				}
			case "video_url":
				video, _ := part["video_url"].(map[string]any)
				if video == nil {
					continue
				}
				if rawURL, ok := video["url"].(string); ok && strings.HasPrefix(rawURL, "data:") {
					blob, err := scope.PutDataURL(rawURL, blobstore.PutOptions{MaxBytes: limit})
					if err != nil {
						return fmt.Errorf("video_url: %w", err)
					}
					delete(video, "url")
					part["blob"] = &blobHandle{blob: blob}
				}
			case "file":
				file, _ := part["file"].(map[string]any)
				if file == nil {
					continue
				}
				if fileData, ok := file["file_data"].(string); ok && strings.HasPrefix(fileData, "data:") {
					filename, _ := file["filename"].(string)
					blob, err := scope.PutDataURL(fileData, blobstore.PutOptions{Filename: filename, MaxBytes: limit})
					if err != nil {
						return fmt.Errorf("file: %w", err)
					}
					delete(file, "file_data")
					part["blob"] = &blobHandle{blob: blob}
				}
			case "input_audio":
				audio, _ := part["input_audio"].(map[string]any)
				if audio == nil {
					continue
				}
				if encoded, ok := audio["data"].(string); ok && encoded != "" && !strings.HasPrefix(encoded, "http://") && !strings.HasPrefix(encoded, "https://") {
					format, _ := audio["format"].(string)
					mimeType := audioMIMEForFormat(format)
					var blob *blobstore.Blob
					if strings.HasPrefix(encoded, "data:") {
						blob, err = scope.PutDataURL(encoded, blobstore.PutOptions{MIME: mimeType, MaxBytes: limit})
					} else {
						blob, err = scope.PutDataURL("data:"+mimeType+";base64,"+encoded, blobstore.PutOptions{MIME: mimeType, MaxBytes: limit})
					}
					if err != nil {
						return fmt.Errorf("input_audio: %w", err)
					}
					delete(audio, "data")
					part["blob"] = &blobHandle{blob: blob}
				}
			}
		}
	}
	return nil
}

func (inv *invocation) convertResponsesMediaToBlobs(body map[string]any) error {
	rawInput, _ := body["input"].([]any)
	if len(rawInput) == 0 {
		return nil
	}
	scope, err := inv.ensureBlobScope()
	if err != nil {
		return err
	}
	limit := inv.effectiveMaxUploadBytes()
	for _, rawItem := range rawInput {
		item, ok := rawItem.(map[string]any)
		if !ok {
			continue
		}
		blocks, ok := item["content"].([]any)
		if !ok {
			continue
		}
		for _, rawBlock := range blocks {
			block, ok := rawBlock.(map[string]any)
			if !ok {
				continue
			}
			switch block["type"] {
			case "input_image":
				if rawURL, ok := block["image_url"].(string); ok && strings.HasPrefix(rawURL, "data:") {
					blob, err := scope.PutDataURL(rawURL, blobstore.PutOptions{MaxBytes: limit})
					if err != nil {
						return fmt.Errorf("input_image: %w", err)
					}
					delete(block, "image_url")
					block["blob"] = &blobHandle{blob: blob}
				}
			case "input_video":
				if rawURL, ok := block["video_url"].(string); ok && strings.HasPrefix(rawURL, "data:") {
					blob, err := scope.PutDataURL(rawURL, blobstore.PutOptions{MaxBytes: limit})
					if err != nil {
						return fmt.Errorf("input_video: %w", err)
					}
					delete(block, "video_url")
					block["blob"] = &blobHandle{blob: blob}
				}
			case "input_file":
				if fileData, ok := block["file_data"].(string); ok && strings.HasPrefix(fileData, "data:") {
					filename, _ := block["filename"].(string)
					blob, err := scope.PutDataURL(fileData, blobstore.PutOptions{Filename: filename, MaxBytes: limit})
					if err != nil {
						return fmt.Errorf("input_file: %w", err)
					}
					delete(block, "file_data")
					block["blob"] = &blobHandle{blob: blob}
				}
			case "input_audio":
				audio, _ := block["input_audio"].(map[string]any)
				if audio == nil {
					continue
				}
				if encoded, ok := audio["data"].(string); ok && encoded != "" && !strings.HasPrefix(encoded, "http://") && !strings.HasPrefix(encoded, "https://") {
					format, _ := audio["format"].(string)
					mimeType := audioMIMEForFormat(format)
					var blob *blobstore.Blob
					if strings.HasPrefix(encoded, "data:") {
						blob, err = scope.PutDataURL(encoded, blobstore.PutOptions{MIME: mimeType, MaxBytes: limit})
					} else {
						blob, err = scope.PutDataURL("data:"+mimeType+";base64,"+encoded, blobstore.PutOptions{MIME: mimeType, MaxBytes: limit})
					}
					if err != nil {
						return fmt.Errorf("input_audio: %w", err)
					}
					delete(audio, "data")
					block["blob"] = &blobHandle{blob: blob}
				}
			}
		}
	}
	return nil
}

func (inv *invocation) convertVideoMediaToBlobs(body map[string]any) error {
	scope, err := inv.ensureBlobScope()
	if err != nil {
		return err
	}
	limit := inv.effectiveMaxUploadBytes()
	for _, field := range []string{"frame_images", "input_references"} {
		list, ok := body[field].([]any)
		if !ok {
			continue
		}
		for _, rawItem := range list {
			item, ok := rawItem.(map[string]any)
			if !ok {
				continue
			}
			for _, key := range []string{"url", "image_url", "video_url"} {
				if rawURL, ok := item[key].(string); ok && strings.HasPrefix(rawURL, "data:") {
					blob, err := scope.PutDataURL(rawURL, blobstore.PutOptions{MaxBytes: limit})
					if err != nil {
						return fmt.Errorf("%s: %w", field, err)
					}
					delete(item, key)
					item["blob"] = &blobHandle{blob: blob}
					break
				}
			}
		}
	}
	return nil
}

func audioMIMEForFormat(format string) string {
	switch strings.ToLower(strings.TrimSpace(format)) {
	case "wav":
		return "audio/wav"
	case "mp3", "mpeg":
		return "audio/mpeg"
	case "aiff", "aif":
		return "audio/aiff"
	case "aac":
		return "audio/aac"
	case "ogg", "opus":
		return "audio/ogg"
	case "flac":
		return "audio/flac"
	case "m4a":
		return "audio/mp4"
	case "webm":
		return "audio/webm"
	case "pcm", "pcm16", "pcm24", "l16":
		return "audio/pcm"
	default:
		return "application/octet-stream"
	}
}
