package luaplugin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"mime/multipart"
	"net/http"
	"path"
	"regexp"
	"strings"
	"sync"
	"time"

	lua "github.com/TheSlopMachine/gopher-lua"
	"github.com/TheSlopMachine/llm-router/internal/services/dockerhost"
	"github.com/TheSlopMachine/llm-router/internal/services/luaplugin/luavalue"
)

// uploadFramingBytes is the extra Content-Length a multipart body may
// carry around one file. The stream still stops at max_size.
const uploadFramingBytes = 1 << 20

var environmentNamePattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// MaxViewUploadBytes is the largest file ui.upload accepts.
func MaxViewUploadBytes() int64 { return maxUploadBytes }

func uploadMaxSize(node map[string]any) int64 {
	switch value := node["max_size"].(type) {
	case string:
		parsed, err := luavalue.ParseSize(value)
		if err == nil {
			return parsed
		}
	case float64:
		if math.IsNaN(value) || math.IsInf(value, 0) || value <= 0 || value >= 0x1p63 || value != math.Trunc(value) {
			return 0
		}
		return int64(value)
	case int64:
		return value
	}
	return 0
}

func readUploadBinding(node map[string]any, renderer *treeRenderer) (*uploadBinding, error) {
	if bind, _ := node["bind"].(string); bind == "" {
		return nil, errors.New("ui.upload needs bind")
	}
	maximum := uploadMaxSize(node)
	if maximum <= 0 || maximum > maxUploadBytes {
		return nil, errors.New("ui.upload max_size must be a size up to 128GiB")
	}
	target, _ := node["target"].(map[string]any)
	if target == nil {
		return nil, errors.New("ui.upload needs target { container, port, path }")
	}
	container, _ := target["container"].(string)
	pathValue, _ := target["path"].(string)
	port := 0
	switch value := target["port"].(type) {
	case float64:
		if !math.IsNaN(value) && !math.IsInf(value, 0) && value == math.Trunc(value) && value >= 1 && value <= 65535 {
			port = int(value)
		}
	case int:
		port = value
	case int64:
		port = int(value)
	}
	if !dockerhost.ValidKey(container) {
		return nil, errors.New("ui.upload target.container must be a container key")
	}
	if port < 1 || port > 65535 {
		return nil, errors.New("ui.upload target.port must be a TCP port")
	}
	if !validUploadPath(pathValue) {
		return nil, errors.New("ui.upload target.path must be a clean absolute path such as /uploads")
	}
	authorization, authorizationEnv, err := readUploadAuthorization(target["authorization"])
	if err != nil {
		return nil, err
	}
	complete := ""
	if handle, ok := node["on_complete"].(string); ok && handle != "" {
		action, found := renderer.handles[handle]
		if !found {
			return nil, errors.New("ui.upload on_complete must be an action of the view")
		}
		complete = action.name
	}
	accept := []string{}
	switch value := node["accept"].(type) {
	case string:
		if value != "" {
			accept = []string{value}
		}
	case []any:
		for _, item := range value {
			text, _ := item.(string)
			if text != "" {
				accept = append(accept, text)
			}
		}
	}
	multiple, _ := node["multiple"].(bool)
	stripUploadAuthorization(node)
	return &uploadBinding{
		container: container, port: port, path: pathValue, complete: complete,
		multiple: multiple, accept: accept,
		authorization: authorization, authorizationEnv: authorizationEnv,
	}, nil
}

func hasControlCharacter(text string) bool {
	for _, r := range text {
		if r < 0x20 || r == 0x7f {
			return true
		}
	}
	return false
}

func validUploadPath(pathValue string) bool {
	if pathValue == "" || pathValue == "/" || !strings.HasPrefix(pathValue, "/") || strings.HasPrefix(pathValue, "//") {
		return false
	}
	if strings.Contains(pathValue, "..") || strings.ContainsAny(pathValue, `?\#% `) || hasControlCharacter(pathValue) {
		return false
	}
	return path.Clean(pathValue) == pathValue
}

func readUploadAuthorization(value any) (string, string, error) {
	if value == nil {
		return "", "", nil
	}
	switch typed := value.(type) {
	case string:
		trimmed := strings.TrimSpace(typed)
		if trimmed == "" || hasControlCharacter(trimmed) {
			return "", "", errors.New("ui.upload target.authorization must be a non-empty header value")
		}
		return trimmed, "", nil
	case map[string]any:
		environment, _ := typed["env"].(string)
		if environment == "" || len(typed) != 1 || !environmentNamePattern.MatchString(environment) {
			return "", "", errors.New("ui.upload target.authorization must be a string or { env = \"NAME\" }")
		}
		return "", environment, nil
	default:
		return "", "", errors.New("ui.upload target.authorization must be a string or { env = \"NAME\" }")
	}
}

func stripUploadAuthorization(node map[string]any) {
	target, _ := node["target"].(map[string]any)
	if target == nil {
		return
	}
	delete(target, "authorization")
}

func authorizationHeader(value string) string {
	trimmed := strings.TrimSpace(value)
	if strings.Contains(trimmed, " ") {
		return trimmed
	}
	return "Bearer " + trimmed
}

func sanitizeUploadName(name string) (string, error) {
	if name == "" || name == "." || name == ".." || hasControlCharacter(name) {
		return "", fmt.Errorf("%w: the file name is not allowed", ErrViewRejected)
	}
	if strings.ContainsAny(name, `/\`) || path.IsAbs(name) || path.Base(name) != name {
		return "", fmt.Errorf("%w: the file name is not allowed", ErrViewRejected)
	}
	return name, nil
}

func acceptsUpload(name string, accept []string) bool {
	if len(accept) == 0 {
		return true
	}
	lower := strings.ToLower(name)
	for _, rule := range accept {
		rule = strings.ToLower(strings.TrimSpace(rule))
		if rule == "" {
			continue
		}
		if strings.HasPrefix(rule, ".") && strings.HasSuffix(lower, rule) {
			return true
		}
		if rule == lower {
			return true
		}
	}
	return false
}

// ViewUpload streams one file of a ui.upload widget into the plugin container
// and then runs on_complete. The bytes never enter Lua or view state.
func (s *Service) ViewUpload(ctx context.Context, login, sessionID string, revision int, bind, filename, contentType string, size int64, body io.Reader) (*ViewRender, error) {
	session, err := s.views.get(login, sessionID)
	if err != nil {
		return nil, err
	}
	if !session.action.TryLock() {
		return nil, ErrViewBusy
	}
	unlock := sync.OnceFunc(session.action.Unlock)
	defer unlock()
	// Check revision and binding after acquiring the action lock so a
	// concurrent event cannot swap the view or binding in between.
	session.mutex.Lock()
	if session.closed || session.closing {
		session.mutex.Unlock()
		return nil, ErrViewSessionMissing
	}
	if revision != session.revision {
		session.mutex.Unlock()
		return nil, ErrViewStale
	}
	binding, ok := session.bindings[bind]
	session.lastActive = time.Now()
	session.mutex.Unlock()
	if !ok || binding.kind != "upload" || binding.upload == nil {
		return nil, fmt.Errorf("%w: %q is not an upload field", ErrViewRejected, bind)
	}
	name, err := sanitizeUploadName(filename)
	if err != nil {
		return nil, err
	}
	if !acceptsUpload(name, binding.upload.accept) {
		return nil, fmt.Errorf("%w: the file type is not allowed", ErrViewRejected)
	}
	if size >= 0 && size > binding.maxSize+uploadFramingBytes {
		return nil, fmt.Errorf("%w: the file is larger than max_size", ErrViewRejected)
	}
	session.mutex.Lock()
	session.uploads++
	session.lastActive = time.Now()
	session.mutex.Unlock()
	defer session.finishUpload()

	result, err := s.streamUpload(ctx, session, binding, name, contentType, size, body)
	if err != nil {
		return nil, err
	}
	instance, err := s.sessionInstance(ctx, session)
	if err != nil {
		return nil, err
	}
	return s.viewCall(ctx, session, instance, session.actionTimeout(binding.upload.complete), unlock, func(inv *invocation, view *lua.LTable) error {
		state, _ := view.RawGetString("state").(*lua.LTable)
		setPath(inv.sb.L, state, bind, result)
		if binding.upload.complete == "" {
			return nil
		}
		return inv.runViewAction(view, viewAction{name: binding.upload.complete, args: result}, map[string]any{})
	})
}

func (session *viewSession) finishUpload() {
	session.mutex.Lock()
	if session.uploads > 0 {
		session.uploads--
	}
	session.lastActive = time.Now()
	session.mutex.Unlock()
}

func (session *viewSession) touch() {
	session.mutex.Lock()
	session.lastActive = time.Now()
	session.mutex.Unlock()
}

type activityReader struct {
	reader  io.Reader
	session *viewSession
}

func (reader *activityReader) Read(buffer []byte) (int, error) {
	n, err := reader.reader.Read(buffer)
	if n > 0 {
		reader.session.touch()
	}
	return n, err
}

func (s *Service) resolveUploadAuthorization(ctx context.Context, host DockerHost, policy dockerhost.Policy, binding *uploadBinding) (string, error) {
	if binding.authorization != "" {
		return authorizationHeader(binding.authorization), nil
	}
	if binding.authorizationEnv == "" {
		return "", nil
	}
	environment, err := host.ContainerEnvironment(ctx, policy, binding.container)
	if err != nil {
		return "", err
	}
	value := strings.TrimSpace(environment[binding.authorizationEnv])
	if value == "" || hasControlCharacter(value) {
		return "", fmt.Errorf("the container has no valid %s", binding.authorizationEnv)
	}
	return authorizationHeader(value), nil
}

func (s *Service) streamUpload(ctx context.Context, session *viewSession, binding viewBinding, name, contentType string, size int64, body io.Reader) (map[string]any, error) {
	pluginRecord, err := s.GetSQLite(ctx, session.pluginID)
	if err != nil {
		return nil, err
	}
	policy, declared, err := s.effectiveDockerPolicy(ctx, pluginRecord)
	if err != nil {
		return nil, err
	}
	if !declared {
		return nil, errors.New("the plugin declares no docker table")
	}
	host := s.dockerHost()
	if host == nil {
		return nil, errors.New("docker is not available in this router")
	}
	authorization, err := s.resolveUploadAuthorization(ctx, host, policy, binding.upload)
	if err != nil {
		return nil, err
	}
	opened, err := host.OpenHTTP(policy, binding.upload.container, binding.upload.port, uploadTimeout)
	if err != nil {
		return nil, err
	}
	reader, pipeWriter := io.Pipe()
	defer reader.Close()
	writer := multipart.NewWriter(pipeWriter)
	done := make(chan struct{})
	var copied int64
	var pipeErr error
	go func() {
		defer close(done)
		part, err := writer.CreateFormFile("file", name)
		if err != nil {
			pipeErr = err
			_ = pipeWriter.CloseWithError(err)
			return
		}
		written, err := io.Copy(part, io.LimitReader(&activityReader{reader: body, session: session}, binding.maxSize+1))
		copied = written
		if err != nil {
			pipeErr = err
			_ = pipeWriter.CloseWithError(err)
			return
		}
		if written > binding.maxSize {
			pipeErr = fmt.Errorf("%w: the file is larger than max_size", ErrViewRejected)
			_ = pipeWriter.CloseWithError(pipeErr)
			return
		}
		if err := writer.Close(); err != nil {
			pipeErr = err
			_ = pipeWriter.CloseWithError(err)
			return
		}
		_ = pipeWriter.Close()
	}()
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, opened.BaseURL+binding.upload.path, reader)
	if err != nil {
		_ = reader.CloseWithError(err)
		<-done
		return nil, err
	}
	request.Header.Set("Content-Type", writer.FormDataContentType())
	if contentType != "" {
		request.Header.Set("X-Upload-Content-Type", contentType)
	}
	if authorization != "" {
		request.Header.Set("Authorization", authorization)
	}
	response, err := opened.Client.Do(request)
	if err != nil {
		_ = reader.CloseWithError(err)
		<-done
		if errors.Is(pipeErr, ErrViewRejected) {
			return nil, pipeErr
		}
		return nil, err
	}
	defer response.Body.Close()
	answer, err := io.ReadAll(io.LimitReader(response.Body, 1<<20))
	// Close the pipe reader before waiting so an early container response
	// that did not drain the request body cannot deadlock the writer goroutine.
	_ = reader.Close()
	<-done
	if errors.Is(pipeErr, ErrViewRejected) {
		return nil, pipeErr
	}
	if err != nil {
		return nil, err
	}
	if response.StatusCode < 200 || response.StatusCode > 299 {
		detail := strings.TrimSpace(string(answer))
		if detail == "" {
			detail = response.Status
		}
		return nil, fmt.Errorf("the container refused the upload: %s", detail)
	}
	if pipeErr != nil {
		return nil, pipeErr
	}
	result := map[string]any{"name": name, "type": contentType, "size": copied}
	if len(answer) > 0 {
		decoded := map[string]any{}
		if err := json.Unmarshal(answer, &decoded); err == nil {
			for key, value := range decoded {
				result[key] = value
			}
		}
	}
	if _, ok := result["upload_id"]; !ok {
		result["upload_id"] = name
	}
	return result, nil
}
