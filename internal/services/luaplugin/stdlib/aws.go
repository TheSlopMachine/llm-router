package stdlib

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"net/url"
	"sort"
	"strings"
	"time"

	lua "github.com/TheSlopMachine/gopher-lua"
	"github.com/TheSlopMachine/llm-router/internal/services/luaplugin/luavalue"
)

// SignV4Input is one request to sign with AWS Signature Version 4.
type SignV4Input struct {
	Method       string
	URL          string
	Headers      map[string]string
	Body         []byte
	Region       string
	Service      string
	AccessKey    string
	SecretKey    string
	SessionToken string
	Time         time.Time
}

func hmacSHA256(key []byte, data string) []byte {
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(data))
	return mac.Sum(nil)
}

func uriEncode(text string, encodeSlash bool) string {
	var output strings.Builder
	for i := 0; i < len(text); i++ {
		c := text[i]
		if c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-' || c == '_' || c == '.' || c == '~' || c == '/' && !encodeSlash {
			output.WriteByte(c)
			continue
		}
		fmt.Fprintf(&output, "%%%02X", c)
	}
	return output.String()
}

// SignV4 returns the headers to send, the Authorization header included.
func SignV4(input SignV4Input) (map[string]string, error) {
	parsed, err := url.Parse(input.URL)
	if err != nil {
		return nil, err
	}
	at := input.Time.UTC()
	amzDate := at.Format("20060102T150405Z")
	day := at.Format("20060102")
	payloadHash := sha256.Sum256(input.Body)
	headers := map[string]string{}
	for name, value := range input.Headers {
		headers[strings.ToLower(name)] = strings.TrimSpace(value)
	}
	headers["host"] = parsed.Host
	headers["x-amz-date"] = amzDate
	if input.Service == "s3" {
		headers["x-amz-content-sha256"] = hex.EncodeToString(payloadHash[:])
	}
	if input.SessionToken != "" {
		headers["x-amz-security-token"] = input.SessionToken
	}
	names := make([]string, 0, len(headers))
	for name := range headers {
		names = append(names, name)
	}
	sort.Strings(names)
	var canonicalHeaders strings.Builder
	for _, name := range names {
		canonicalHeaders.WriteString(name + ":" + headers[name] + "\n")
	}
	signedHeaders := strings.Join(names, ";")
	query := parsed.Query()
	queryNames := make([]string, 0, len(query))
	for name := range query {
		queryNames = append(queryNames, name)
	}
	sort.Strings(queryNames)
	var queryParts []string
	for _, name := range queryNames {
		values := append([]string{}, query[name]...)
		sort.Strings(values)
		for _, value := range values {
			queryParts = append(queryParts, uriEncode(name, true)+"="+uriEncode(value, true))
		}
	}
	path := parsed.EscapedPath()
	if path == "" {
		path = "/"
	}
	unescaped, err := url.PathUnescape(path)
	if err != nil {
		return nil, err
	}
	canonicalPath := uriEncode(unescaped, false)
	if input.Service != "s3" {
		canonicalPath = uriEncode(canonicalPath, false)
	}
	canonicalRequest := strings.Join([]string{
		strings.ToUpper(input.Method), canonicalPath, strings.Join(queryParts, "&"),
		canonicalHeaders.String(), signedHeaders, hex.EncodeToString(payloadHash[:]),
	}, "\n")
	scope := day + "/" + input.Region + "/" + input.Service + "/aws4_request"
	requestHash := sha256.Sum256([]byte(canonicalRequest))
	stringToSign := "AWS4-HMAC-SHA256\n" + amzDate + "\n" + scope + "\n" + hex.EncodeToString(requestHash[:])
	key := hmacSHA256([]byte("AWS4"+input.SecretKey), day)
	key = hmacSHA256(key, input.Region)
	key = hmacSHA256(key, input.Service)
	key = hmacSHA256(key, "aws4_request")
	signature := hex.EncodeToString(hmacSHA256(key, stringToSign))
	headers["authorization"] = "AWS4-HMAC-SHA256 Credential=" + input.AccessKey + "/" + scope +
		", SignedHeaders=" + signedHeaders + ", Signature=" + signature
	return headers, nil
}

// EventFrame is one AWS event stream message.
type EventFrame struct {
	Headers map[string]any
	Payload []byte
}

// ErrEventStreamChecksum marks a frame whose CRC does not match.
var ErrEventStreamChecksum = errors.New("event stream checksum mismatch")

// maxEventFrame bounds one event stream message.
const maxEventFrame = 16 << 20

// ReadEventFrame reads one frame from reader. It returns io.EOF at a clean
// end of the stream.
func ReadEventFrame(reader io.Reader) (*EventFrame, error) {
	prelude := make([]byte, 12)
	if _, err := io.ReadFull(reader, prelude); err != nil {
		if errors.Is(err, io.ErrUnexpectedEOF) {
			return nil, err
		}
		return nil, err
	}
	total := binary.BigEndian.Uint32(prelude[0:4])
	headerLength := binary.BigEndian.Uint32(prelude[4:8])
	if crc32.ChecksumIEEE(prelude[0:8]) != binary.BigEndian.Uint32(prelude[8:12]) {
		return nil, ErrEventStreamChecksum
	}
	if total < 16 || total > maxEventFrame || headerLength > total-16 {
		return nil, fmt.Errorf("invalid event stream frame length %d", total)
	}
	rest := make([]byte, total-12)
	if _, err := io.ReadFull(reader, rest); err != nil {
		return nil, io.ErrUnexpectedEOF
	}
	message := append(prelude, rest[:len(rest)-4]...)
	if crc32.ChecksumIEEE(message) != binary.BigEndian.Uint32(rest[len(rest)-4:]) {
		return nil, ErrEventStreamChecksum
	}
	headers, err := decodeEventHeaders(rest[:headerLength])
	if err != nil {
		return nil, err
	}
	return &EventFrame{Headers: headers, Payload: rest[headerLength : len(rest)-4]}, nil
}

func decodeEventHeaders(data []byte) (map[string]any, error) {
	headers := map[string]any{}
	for position := 0; position < len(data); {
		nameLength := int(data[position])
		position++
		if position+nameLength+1 > len(data) {
			return nil, errors.New("truncated event stream header")
		}
		name := string(data[position : position+nameLength])
		position += nameLength
		kind := data[position]
		position++
		need := func(n int) error {
			if position+n > len(data) {
				return errors.New("truncated event stream header")
			}
			return nil
		}
		switch kind {
		case 0:
			headers[name] = true
		case 1:
			headers[name] = false
		case 2:
			if err := need(1); err != nil {
				return nil, err
			}
			headers[name] = float64(int8(data[position]))
			position++
		case 3:
			if err := need(2); err != nil {
				return nil, err
			}
			headers[name] = float64(int16(binary.BigEndian.Uint16(data[position:])))
			position += 2
		case 4:
			if err := need(4); err != nil {
				return nil, err
			}
			headers[name] = float64(int32(binary.BigEndian.Uint32(data[position:])))
			position += 4
		case 5, 8:
			if err := need(8); err != nil {
				return nil, err
			}
			headers[name] = float64(int64(binary.BigEndian.Uint64(data[position:])))
			position += 8
		case 6, 7:
			if err := need(2); err != nil {
				return nil, err
			}
			length := int(binary.BigEndian.Uint16(data[position:]))
			position += 2
			if err := need(length); err != nil {
				return nil, err
			}
			headers[name] = string(data[position : position+length])
			position += length
		case 9:
			if err := need(16); err != nil {
				return nil, err
			}
			headers[name] = hex.EncodeToString(data[position : position+16])
			position += 16
		default:
			return nil, fmt.Errorf("unknown event stream header type %d", kind)
		}
	}
	return headers, nil
}

// EncodeEventFrame builds one frame. Header values are strings (type 7),
// booleans, or numbers (type 5).
func EncodeEventFrame(headers map[string]any, payload []byte) ([]byte, error) {
	var headerBytes bytes.Buffer
	names := make([]string, 0, len(headers))
	for name := range headers {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		if len(name) > 255 {
			return nil, fmt.Errorf("header name %q is too long", name)
		}
		headerBytes.WriteByte(byte(len(name)))
		headerBytes.WriteString(name)
		switch value := headers[name].(type) {
		case bool:
			if value {
				headerBytes.WriteByte(0)
			} else {
				headerBytes.WriteByte(1)
			}
		case float64:
			headerBytes.WriteByte(5)
			var buffer [8]byte
			binary.BigEndian.PutUint64(buffer[:], uint64(int64(value)))
			headerBytes.Write(buffer[:])
		case string:
			if len(value) > 65535 {
				return nil, fmt.Errorf("header %q is too long", name)
			}
			headerBytes.WriteByte(7)
			var buffer [2]byte
			binary.BigEndian.PutUint16(buffer[:], uint16(len(value)))
			headerBytes.Write(buffer[:])
			headerBytes.WriteString(value)
		default:
			return nil, fmt.Errorf("header %q has an unsupported value", name)
		}
	}
	total := 12 + headerBytes.Len() + len(payload) + 4
	frame := make([]byte, 0, total)
	frame = binary.BigEndian.AppendUint32(frame, uint32(total))
	frame = binary.BigEndian.AppendUint32(frame, uint32(headerBytes.Len()))
	frame = binary.BigEndian.AppendUint32(frame, crc32.ChecksumIEEE(frame[:8]))
	frame = append(frame, headerBytes.Bytes()...)
	frame = append(frame, payload...)
	frame = binary.BigEndian.AppendUint32(frame, crc32.ChecksumIEEE(frame))
	return frame, nil
}

// EventFrameValue builds the Lua value of a frame, with frame:json().
func EventFrameValue(L *lua.LState, frame *EventFrame) *lua.LTable {
	table := L.NewTable()
	table.RawSetString("headers", luavalue.FromGo(L, frame.Headers))
	table.RawSetString("payload", lua.LString(frame.Payload))
	payload := frame.Payload
	table.RawSetString("json", L.NewFunction(func(L *lua.LState) int {
		value, err := luavalue.Decode(L, payload)
		if err != nil {
			L.RaiseError("event json: %s", err.Error())
		}
		L.Push(value)
		return 1
	}))
	return table
}

// OpenAWS builds the aws module.
func OpenAWS(L *lua.LState, clock Clock) *lua.LTable {
	module := L.NewTable()
	function(L, module, "sign_v4", func(L *lua.LState) int {
		options := luavalue.CheckOptions(L, L.CheckTable(1), "aws.sign_v4", "method", "url", "headers", "body",
			"region", "service", "access_key", "secret_key", "session_token", "time")
		at := clock.Now()
		if options.Has("time") {
			at = fromUnix(options.Number("time", 0, 0, 1e11))
		}
		headers, err := SignV4(SignV4Input{
			Method:       options.String("method", "GET"),
			URL:          options.String("url", ""),
			Headers:      options.StringMap("headers"),
			Body:         []byte(options.String("body", "")),
			Region:       options.String("region", ""),
			Service:      options.String("service", ""),
			AccessKey:    options.String("access_key", ""),
			SecretKey:    options.String("secret_key", ""),
			SessionToken: options.String("session_token", ""),
			Time:         at,
		})
		if err != nil {
			L.RaiseError("aws.sign_v4: %s", err.Error())
		}
		L.Push(luavalue.FromGo(L, headers))
		return 1
	})
	stream := L.NewTable()
	function(L, stream, "decode", func(L *lua.LState) int {
		reader := bytes.NewReader([]byte(L.CheckString(1)))
		frames := L.NewTable()
		for {
			frame, err := ReadEventFrame(reader)
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				L.RaiseError("aws.event_stream.decode: %s", err.Error())
			}
			frames.Append(EventFrameValue(L, frame))
		}
		luavalue.SetShape(L, frames, luavalue.ShapeArray)
		L.Push(frames)
		return 1
	})
	function(L, stream, "encode", func(L *lua.LState) int {
		options := luavalue.CheckOptions(L, L.CheckTable(1), "aws.event_stream.encode", "headers", "payload")
		headers := map[string]any{}
		if table := options.TableField("headers"); table != nil {
			converted, err := luavalue.ToMap(table)
			if err != nil {
				options.Fail("headers", "%s", err.Error())
			}
			headers = converted
		}
		frame, err := EncodeEventFrame(headers, []byte(options.String("payload", "")))
		if err != nil {
			L.RaiseError("aws.event_stream.encode: %s", err.Error())
		}
		pushString(L, string(frame))
		return 1
	})
	module.RawSetString("event_stream", stream)
	return module
}
