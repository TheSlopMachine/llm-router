package stdlib

import (
	"bytes"
	"compress/flate"
	"compress/gzip"
	"compress/zlib"
	"encoding/base64"
	"encoding/csv"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/andybalholm/brotli"
	"github.com/klauspost/compress/zstd"

	lua "github.com/TheSlopMachine/gopher-lua"
	"github.com/TheSlopMachine/llm-router/internal/services/luaplugin/lualib"
	"github.com/TheSlopMachine/llm-router/internal/services/luaplugin/luavalue"
	pluginspec "github.com/TheSlopMachine/llm-router/internal/services/luaplugin/spec"
)

// MaxDecompressed caps decompressed output.
const MaxDecompressed = pluginspec.DecompressedBytes

// ErrDecompressedTooLarge marks output over MaxDecompressed.
var ErrDecompressedTooLarge = errors.New("decompressed output is larger than 64 MiB")

// ReadLimited reads all of reader up to limit bytes.
func ReadLimited(reader io.Reader, limit int64) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(reader, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, ErrDecompressedTooLarge
	}
	return data, nil
}

type codec struct {
	compress   func(data []byte, level int) ([]byte, error)
	decompress func(data []byte, limit int64) ([]byte, error)
}

var codecs = map[string]codec{
	"gzip": {
		compress: func(data []byte, level int) ([]byte, error) {
			var buffer bytes.Buffer
			writer, err := gzip.NewWriterLevel(&buffer, level)
			if err != nil {
				return nil, err
			}
			if _, err := writer.Write(data); err != nil {
				return nil, err
			}
			err = writer.Close()
			return buffer.Bytes(), err
		},
		decompress: func(data []byte, limit int64) ([]byte, error) {
			reader, err := gzip.NewReader(bytes.NewReader(data))
			if err != nil {
				return nil, err
			}
			defer reader.Close()
			return ReadLimited(reader, limit)
		},
	},
	"deflate": {
		compress: func(data []byte, level int) ([]byte, error) {
			var buffer bytes.Buffer
			writer, err := flate.NewWriter(&buffer, level)
			if err != nil {
				return nil, err
			}
			if _, err := writer.Write(data); err != nil {
				return nil, err
			}
			err = writer.Close()
			return buffer.Bytes(), err
		},
		decompress: func(data []byte, limit int64) ([]byte, error) {
			reader := flate.NewReader(bytes.NewReader(data))
			defer reader.Close()
			return ReadLimited(reader, limit)
		},
	},
	"zlib": {
		compress: func(data []byte, level int) ([]byte, error) {
			var buffer bytes.Buffer
			writer, err := zlib.NewWriterLevel(&buffer, level)
			if err != nil {
				return nil, err
			}
			if _, err := writer.Write(data); err != nil {
				return nil, err
			}
			err = writer.Close()
			return buffer.Bytes(), err
		},
		decompress: func(data []byte, limit int64) ([]byte, error) {
			reader, err := zlib.NewReader(bytes.NewReader(data))
			if err != nil {
				return nil, err
			}
			defer reader.Close()
			return ReadLimited(reader, limit)
		},
	},
	"brotli": {
		compress: func(data []byte, level int) ([]byte, error) {
			if level < 0 {
				level = brotli.DefaultCompression
			}
			var buffer bytes.Buffer
			writer := brotli.NewWriterLevel(&buffer, level)
			if _, err := writer.Write(data); err != nil {
				return nil, err
			}
			err := writer.Close()
			return buffer.Bytes(), err
		},
		decompress: func(data []byte, limit int64) ([]byte, error) {
			return ReadLimited(brotli.NewReader(bytes.NewReader(data)), limit)
		},
	},
	"zstd": {
		compress: func(data []byte, level int) ([]byte, error) {
			encoderLevel := zstd.SpeedDefault
			if level >= 0 {
				encoderLevel = zstd.EncoderLevelFromZstd(level)
			}
			encoder, err := zstd.NewWriter(nil, zstd.WithEncoderLevel(encoderLevel))
			if err != nil {
				return nil, err
			}
			defer encoder.Close()
			return encoder.EncodeAll(data, nil), nil
		},
		decompress: func(data []byte, limit int64) ([]byte, error) {
			decoder, err := zstd.NewReader(bytes.NewReader(data), zstd.WithDecoderMaxMemory(uint64(limit)))
			if err != nil {
				return nil, err
			}
			defer decoder.Close()
			return ReadLimited(decoder, limit)
		},
	},
}

// Decompress decodes data with the named codec up to MaxDecompressed.
func Decompress(name string, data []byte) ([]byte, error) {
	selected, ok := codecs[name]
	if !ok {
		return nil, fmt.Errorf("unknown compression %q", name)
	}
	return selected.decompress(data, MaxDecompressed)
}

func decodeBase64(text string) ([]byte, error) {
	cleaned := strings.TrimRight(strings.Map(func(r rune) rune {
		switch r {
		case '\n', '\r', ' ', '\t':
			return -1
		case '-':
			return '+'
		case '_':
			return '/'
		}
		return r
	}, text), "=")
	return base64.RawStdEncoding.DecodeString(cleaned)
}

func queryTable(L *lua.LState, values url.Values) *lua.LTable {
	table := L.NewTable()
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		items := values[key]
		if len(items) == 1 {
			table.RawSetString(key, lua.LString(items[0]))
			continue
		}
		list := L.NewTable()
		for i, item := range items {
			list.RawSetInt(i+1, lua.LString(item))
		}
		table.RawSetString(key, list)
	}
	return table
}

// QueryValues reads a Lua table of name to string, number, boolean or an
// array of them. Arrays repeat the key.
func QueryValues(L *lua.LState, table *lua.LTable, caller string) url.Values {
	values := url.Values{}
	scalar := func(value lua.LValue, name string) string {
		switch typed := value.(type) {
		case lua.LString:
			return string(typed)
		case lua.LNumber:
			return lualib.FormatNumber(float64(typed))
		case lua.LBool:
			return strconv.FormatBool(bool(typed))
		default:
			L.RaiseError("%s: value of %q must be a string, number or boolean", caller, name)
			return ""
		}
	}
	table.ForEach(func(key, value lua.LValue) {
		name, ok := key.(lua.LString)
		if !ok {
			L.RaiseError("%s: keys must be strings", caller)
		}
		if list, ok := value.(*lua.LTable); ok {
			for i := 1; i <= list.Len(); i++ {
				values.Add(string(name), scalar(list.RawGetInt(i), string(name)))
			}
			return
		}
		values.Add(string(name), scalar(value, string(name)))
	})
	return values
}

func openBase64(L *lua.LState) *lua.LTable {
	module := L.NewTable()
	function(L, module, "encode", func(L *lua.LState) int {
		data := L.CheckString(1)
		options := luavalue.CheckOptions(L, L.Get(2), "encoding.base64.encode", "url", "padding")
		urlAlphabet := options.Bool("url", false)
		encoding := base64.StdEncoding
		if urlAlphabet {
			encoding = base64.URLEncoding
		}
		if !options.Bool("padding", !urlAlphabet) {
			encoding = encoding.WithPadding(base64.NoPadding)
		}
		pushString(L, encoding.EncodeToString([]byte(data)))
		return 1
	})
	function(L, module, "decode", func(L *lua.LState) int {
		decoded, err := decodeBase64(L.CheckString(1))
		if err != nil {
			L.RaiseError("encoding.base64.decode: %s", err.Error())
		}
		pushString(L, string(decoded))
		return 1
	})
	return module
}

func openHex(L *lua.LState) *lua.LTable {
	module := L.NewTable()
	function(L, module, "encode", func(L *lua.LState) int {
		pushString(L, hex.EncodeToString([]byte(L.CheckString(1))))
		return 1
	})
	function(L, module, "decode", func(L *lua.LState) int {
		decoded, err := hex.DecodeString(L.CheckString(1))
		if err != nil {
			L.RaiseError("encoding.hex.decode: %s", err.Error())
		}
		pushString(L, string(decoded))
		return 1
	})
	return module
}

func openURL(L *lua.LState) *lua.LTable {
	module := L.NewTable()
	function(L, module, "encode", func(L *lua.LState) int {
		pushString(L, url.QueryEscape(L.CheckString(1)))
		return 1
	})
	function(L, module, "decode", func(L *lua.LState) int {
		decoded, err := url.QueryUnescape(L.CheckString(1))
		if err != nil {
			L.RaiseError("encoding.url.decode: %s", err.Error())
		}
		pushString(L, decoded)
		return 1
	})
	function(L, module, "parse", func(L *lua.LState) int {
		parsed, err := url.Parse(L.CheckString(1))
		if err != nil {
			L.RaiseError("encoding.url.parse: %s", err.Error())
		}
		result := L.NewTable()
		result.RawSetString("scheme", lua.LString(parsed.Scheme))
		if parsed.User != nil {
			result.RawSetString("user", lua.LString(parsed.User.Username()))
			if password, ok := parsed.User.Password(); ok {
				result.RawSetString("password", lua.LString(password))
			}
		}
		result.RawSetString("host", lua.LString(parsed.Hostname()))
		if port := parsed.Port(); port != "" {
			number, _ := strconv.Atoi(port)
			result.RawSetString("port", lua.LNumber(number))
		}
		result.RawSetString("path", lua.LString(parsed.Path))
		result.RawSetString("query", queryTable(L, parsed.Query()))
		if parsed.Fragment != "" {
			result.RawSetString("fragment", lua.LString(parsed.Fragment))
		}
		L.Push(result)
		return 1
	})
	function(L, module, "build", func(L *lua.LState) int {
		options := luavalue.CheckOptions(L, L.CheckTable(1), "encoding.url.build", "scheme", "user", "password", "host", "port", "path", "query", "fragment")
		built := url.URL{
			Scheme:   options.String("scheme", "https"),
			Host:     options.String("host", ""),
			Path:     options.String("path", ""),
			Fragment: options.String("fragment", ""),
		}
		if port := options.Integer("port", 0, 0, 65535); port != 0 {
			built.Host += ":" + strconv.Itoa(port)
		}
		if user := options.String("user", ""); user != "" {
			if options.Has("password") {
				built.User = url.UserPassword(user, options.String("password", ""))
			} else {
				built.User = url.User(user)
			}
		}
		if query := options.TableField("query"); query != nil {
			built.RawQuery = QueryValues(L, query, "encoding.url.build").Encode()
		}
		pushString(L, built.String())
		return 1
	})
	function(L, module, "join", func(L *lua.LState) int {
		base, err := url.Parse(L.CheckString(1))
		if err != nil {
			L.RaiseError("encoding.url.join: %s", err.Error())
		}
		reference, err := url.Parse(L.CheckString(2))
		if err != nil {
			L.RaiseError("encoding.url.join: %s", err.Error())
		}
		pushString(L, base.ResolveReference(reference).String())
		return 1
	})
	return module
}

func openForm(L *lua.LState) *lua.LTable {
	module := L.NewTable()
	function(L, module, "encode", func(L *lua.LState) int {
		pushString(L, QueryValues(L, L.CheckTable(1), "encoding.form.encode").Encode())
		return 1
	})
	function(L, module, "decode", func(L *lua.LState) int {
		values, err := url.ParseQuery(L.CheckString(1))
		if err != nil {
			L.RaiseError("encoding.form.decode: %s", err.Error())
		}
		L.Push(queryTable(L, values))
		return 1
	})
	return module
}

func openUTF8(L *lua.LState) *lua.LTable {
	module := L.NewTable()
	function(L, module, "length", func(L *lua.LState) int {
		text := L.CheckString(1)
		if !utf8.ValidString(text) {
			L.Push(lua.LNil)
			return 1
		}
		L.Push(lua.LNumber(utf8.RuneCountInString(text)))
		return 1
	})
	function(L, module, "valid", func(L *lua.LState) int {
		L.Push(lua.LBool(utf8.ValidString(L.CheckString(1))))
		return 1
	})
	function(L, module, "sanitize", func(L *lua.LState) int {
		replacement := "\uFFFD"
		if L.GetTop() >= 2 {
			replacement = L.CheckString(2)
		}
		pushString(L, strings.ToValidUTF8(L.CheckString(1), replacement))
		return 1
	})
	function(L, module, "sub", func(L *lua.LState) int {
		runes := []rune(L.CheckString(1))
		count := len(runes)
		position := func(value int) int {
			if value < 0 {
				value += count + 1
			}
			return value
		}
		start := position(L.OptInt(2, 1))
		end := position(L.OptInt(3, -1))
		if start < 1 {
			start = 1
		}
		if end > count {
			end = count
		}
		if start > end {
			L.Push(lua.LString(""))
			return 1
		}
		pushString(L, string(runes[start-1:end]))
		return 1
	})
	function(L, module, "codepoints", func(L *lua.LState) int {
		text := L.CheckString(1)
		result := L.NewTable()
		index := 1
		for _, r := range text {
			result.RawSetInt(index, lua.LNumber(r))
			index++
		}
		luavalue.SetShape(L, result, luavalue.ShapeArray)
		L.Push(result)
		return 1
	})
	return module
}

func openCodec(L *lua.LState, name string) *lua.LTable {
	selected := codecs[name]
	module := L.NewTable()
	function(L, module, "compress", func(L *lua.LState) int {
		level := L.OptInt(2, -1)
		output, err := selected.compress([]byte(L.CheckString(1)), level)
		if err != nil {
			L.RaiseError("encoding.%s.compress: %s", name, err.Error())
		}
		pushString(L, string(output))
		return 1
	})
	function(L, module, "decompress", func(L *lua.LState) int {
		limit := int64(MaxDecompressed)
		if memoryLimit := L.MemoryLimit(); memoryLimit > 0 {
			if free := memoryLimit - L.MemoryEstimate(); free < limit {
				limit = free
			}
		}
		if limit < 0 {
			limit = 0
		}
		output, err := selected.decompress([]byte(L.CheckString(1)), limit)
		if err != nil {
			L.RaiseError("encoding.%s.decompress: %s", name, err.Error())
		}
		pushString(L, string(output))
		return 1
	})
	return module
}

func openCSV(L *lua.LState) *lua.LTable {
	module := L.NewTable()
	function(L, module, "decode", func(L *lua.LState) int {
		text := L.CheckString(1)
		options := luavalue.CheckOptions(L, L.Get(2), "encoding.csv.decode", "separator", "header")
		reader := csv.NewReader(strings.NewReader(text))
		reader.FieldsPerRecord = -1
		if separator := options.String("separator", ","); separator != "," {
			runes := []rune(separator)
			if len(runes) != 1 {
				options.Fail("separator", "must be one character")
			}
			reader.Comma = runes[0]
		}
		records, err := reader.ReadAll()
		if err != nil {
			L.RaiseError("encoding.csv.decode: %s", err.Error())
		}
		rows := L.NewTable()
		header := options.Bool("header", false)
		var names []string
		for _, record := range records {
			if header && names == nil {
				names = record
				continue
			}
			row := L.NewTable()
			for i, field := range record {
				if header {
					if i < len(names) {
						row.RawSetString(names[i], lua.LString(field))
					}
					continue
				}
				row.RawSetInt(i+1, lua.LString(field))
			}
			rows.Append(row)
		}
		luavalue.SetShape(L, rows, luavalue.ShapeArray)
		L.Push(rows)
		return 1
	})
	function(L, module, "encode", func(L *lua.LState) int {
		rows := L.CheckTable(1)
		options := luavalue.CheckOptions(L, L.Get(2), "encoding.csv.encode", "separator", "header")
		var buffer bytes.Buffer
		writer := csv.NewWriter(&buffer)
		if separator := options.String("separator", ","); separator != "," {
			runes := []rune(separator)
			if len(runes) != 1 {
				options.Fail("separator", "must be one character")
			}
			writer.Comma = runes[0]
		}
		var header []string
		if headerTable := options.TableField("header"); headerTable != nil {
			header = luavalue.StringArray(L, headerTable, "encoding.csv.encode: header")
			_ = writer.Write(header)
		}
		for i := 1; i <= rows.Len(); i++ {
			row, ok := rows.RawGetInt(i).(*lua.LTable)
			if !ok {
				L.RaiseError("encoding.csv.encode: row %d must be a table", i)
			}
			var fields []string
			if header != nil {
				for _, name := range header {
					fields = append(fields, lualib.ToString(L, row.RawGetString(name)))
				}
			} else {
				for j := 1; j <= row.Len(); j++ {
					fields = append(fields, lualib.ToString(L, row.RawGetInt(j)))
				}
			}
			if err := writer.Write(fields); err != nil {
				L.RaiseError("encoding.csv.encode: %s", err.Error())
			}
		}
		writer.Flush()
		pushString(L, buffer.String())
		return 1
	})
	return module
}

// OpenEncoding builds the encoding module.
func OpenEncoding(L *lua.LState) *lua.LTable {
	module := L.NewTable()
	module.RawSetString("base64", openBase64(L))
	module.RawSetString("hex", openHex(L))
	module.RawSetString("url", openURL(L))
	module.RawSetString("form", openForm(L))
	module.RawSetString("utf8", openUTF8(L))
	module.RawSetString("binary", openBinary(L))
	module.RawSetString("csv", openCSV(L))
	for _, name := range []string{"gzip", "deflate", "zlib", "brotli", "zstd"} {
		module.RawSetString(name, openCodec(L, name))
	}
	function(L, module, "bytes", func(L *lua.LState) int {
		text := L.CheckString(1)
		start := L.OptInt(2, 1)
		end := L.OptInt(3, len(text))
		if start < 0 {
			start += len(text) + 1
		}
		if end < 0 {
			end += len(text) + 1
		}
		if start < 1 {
			start = 1
		}
		if end > len(text) {
			end = len(text)
		}
		result := L.CreateTable(max(end-start+1, 0), 0)
		for i := start; i <= end; i++ {
			result.RawSetInt(i-start+1, lua.LNumber(text[i-1]))
		}
		luavalue.SetShape(L, result, luavalue.ShapeArray)
		L.Push(result)
		return 1
	})
	function(L, module, "from_bytes", func(L *lua.LState) int {
		values := L.CheckTable(1)
		count := values.Len()
		output := make([]byte, count)
		for i := 1; i <= count; i++ {
			number, ok := values.RawGetInt(i).(lua.LNumber)
			if !ok || number < 0 || number > 255 || float64(number) != float64(int(number)) {
				L.RaiseError("encoding.from_bytes: item %d must be a byte value", i)
			}
			output[i-1] = byte(number)
		}
		pushString(L, string(output))
		return 1
	})
	return module
}
