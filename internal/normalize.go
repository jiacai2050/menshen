package menshen

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"slices"
	"strconv"
	"sync"
)

var (
	bufferPool = sync.Pool{
		New: func() any { return new(bytes.Buffer) },
	}
)

// requestFields is a decoded top-level JSON object. Each field also keeps its
// raw value bytes (a subslice of the input body) so a patched request body can
// reuse untouched fields verbatim instead of re-encoding them.
type requestFields struct {
	values map[string]any
	raw    map[string][]byte
}

type analyzeOptions struct {
	injectStreamOptions bool
	excludeCacheField   func(key string, value any) bool
}

var (
	openAIAnalyzeOptions = analyzeOptions{
		injectStreamOptions: true,
		excludeCacheField:   shouldExcludeCacheField,
	}
	anthropicAnalyzeOptions = analyzeOptions{
		injectStreamOptions: false,
		excludeCacheField:   shouldExcludeAnthropicCacheField,
	}
)

func analyzeRequestCommon(path string, body []byte, modelOverride string, cacheEnabled bool, opts analyzeOptions) (RequestMeta, error) {
	if len(body) == 0 {
		return RequestMeta{EffectiveBody: body}, nil
	}

	fields, ok := decodeJSONObject(body)
	if !ok {
		return RequestMeta{EffectiveBody: body}, nil
	}

	return analyzeDecodedRequest(path, body, fields, modelOverride, cacheEnabled, opts)
}

func analyzeDecodedRequest(path string, body []byte, fields requestFields, modelOverride string, cacheEnabled bool, opts analyzeOptions) (RequestMeta, error) {
	meta := RequestMeta{
		EffectiveBody: body,
	}

	values := fields.values
	var overrides map[string][]byte
	patch := func(key string, value any, raw []byte) {
		if overrides == nil {
			overrides = make(map[string][]byte, 2)
			values = maps.Clone(fields.values)
		}
		values[key] = value
		overrides[key] = raw
	}

	if modelOverride != "" {
		if current, ok := values["model"].(string); !ok || current != modelOverride {
			raw, err := json.Marshal(modelOverride)
			if err != nil {
				return meta, fmt.Errorf("marshal model override: %w", err)
			}
			patch("model", modelOverride, raw)
		}
	}

	if model, ok := values["model"].(string); ok {
		meta.EffectiveModel = model
	}

	if stream, ok := values["stream"].(bool); ok {
		meta.Stream = stream
	}

	if meta.Stream && opts.injectStreamOptions {
		if _, exists := values["stream_options"]; !exists {
			patch("stream_options", map[string]any{"include_usage": true}, []byte(`{"include_usage":true}`))
		}
	}

	if overrides != nil {
		effectiveBody, err := buildEffectiveBody(values, fields.raw, overrides)
		if err != nil {
			return meta, fmt.Errorf("marshal effective request body: %w", err)
		}
		meta.EffectiveBody = effectiveBody
	}

	if cacheEnabled {
		cacheKey, err := buildCacheKeyWithFilter(path, values, opts.excludeCacheField)
		if err != nil {
			return meta, fmt.Errorf("build cache key: %w", err)
		}
		meta.CacheKey = cacheKey
	}

	return meta, nil
}

// AnalyzeRequest inspects a request body and only rewrites it when a model
// override or injected stream options require it.
func AnalyzeRequest(path string, body []byte, modelOverride string, cacheEnabled bool) (RequestMeta, error) {
	return analyzeRequestCommon(path, body, modelOverride, cacheEnabled, openAIAnalyzeOptions)
}

// AnalyzeAnthropicRequest inspects an Anthropic request body, applying model overrides
// and computing cache keys without injecting stream options.
func AnalyzeAnthropicRequest(path string, body []byte, modelOverride string, cacheEnabled bool) (RequestMeta, error) {
	return analyzeRequestCommon(path, body, modelOverride, cacheEnabled, anthropicAnalyzeOptions)
}

// decodeJSONObject decodes the top level of a JSON object in a single pass,
// capturing the raw bytes of each value alongside its decoded form.
func decodeJSONObject(body []byte) (requestFields, bool) {
	fields := requestFields{
		values: make(map[string]any),
		raw:    make(map[string][]byte),
	}

	decoder := json.NewDecoder(bytes.NewReader(body))
	token, err := decoder.Token()
	if err != nil || token != json.Delim('{') {
		return requestFields{}, false
	}

	for decoder.More() {
		token, err := decoder.Token()
		if err != nil {
			return requestFields{}, false
		}
		key, ok := token.(string)
		if !ok {
			return requestFields{}, false
		}

		start := decoder.InputOffset()
		var value any
		if err := decoder.Decode(&value); err != nil {
			return requestFields{}, false
		}
		end := decoder.InputOffset()

		fields.values[key] = value
		// The span starts at the ":" separating key and value; trimming it
		// leaves the value bytes verbatim.
		fields.raw[key] = bytes.TrimLeft(body[start:end], ": \t\r\n")
	}

	token, err = decoder.Token()
	if err != nil || token != json.Delim('}') {
		return requestFields{}, false
	}
	return fields, true
}

// buildEffectiveBody re-encodes the top-level object with sorted keys, using
// each field's raw bytes (patched fields use their override).
func buildEffectiveBody(values map[string]any, rawFields map[string][]byte, overrides map[string][]byte) ([]byte, error) {
	buf := bufferPool.Get().(*bytes.Buffer)
	buf.Reset()
	defer bufferPool.Put(buf)

	if err := buf.WriteByte('{'); err != nil {
		return nil, err
	}
	for i, key := range sortedKeys(values) {
		if i > 0 {
			if err := buf.WriteByte(','); err != nil {
				return nil, err
			}
		}
		if err := encodeString(buf, key); err != nil {
			return nil, err
		}
		if err := buf.WriteByte(':'); err != nil {
			return nil, err
		}
		raw, ok := overrides[key]
		if !ok {
			raw = rawFields[key]
		}
		if _, err := buf.Write(raw); err != nil {
			return nil, err
		}
	}
	if err := buf.WriteByte('}'); err != nil {
		return nil, err
	}
	return bytes.Clone(buf.Bytes()), nil
}

const cacheVersion = "v1"

// buildCacheKey is exposed for unit tests (e.g. normalize_test.go). In runtime proxying,
// cache keys are built via analyzeRequestCommon / PrepareBody.
func buildCacheKey(path string, payload map[string]any) (string, error) {
	return buildCacheKeyWithFilter(path, payload, shouldExcludeCacheField)
}

func buildCacheKeyWithFilter(path string, payload map[string]any, excludeFn func(key string, value any) bool) (string, error) {
	buf := bufferPool.Get().(*bytes.Buffer)
	buf.Reset()
	defer bufferPool.Put(buf)

	if _, err := buf.WriteString(`{"path":`); err != nil {
		return "", err
	}
	if err := encodeString(buf, path); err != nil {
		return "", err
	}
	if _, err := buf.WriteString(`,"request":{`); err != nil {
		return "", err
	}
	written := 0
	for _, key := range sortedKeys(payload) {
		if excludeFn(key, payload[key]) {
			continue
		}
		if written > 0 {
			if err := buf.WriteByte(','); err != nil {
				return "", err
			}
		}
		written++
		if err := encodeString(buf, key); err != nil {
			return "", err
		}
		if err := buf.WriteByte(':'); err != nil {
			return "", err
		}
		if err := writeCanonicalJSON(buf, payload[key]); err != nil {
			return "", err
		}
	}
	if _, err := buf.WriteString(`}}`); err != nil {
		return "", err
	}

	sum := sha256.Sum256(buf.Bytes())
	return cacheVersion + ":" + hex.EncodeToString(sum[:]), nil
}

func sortedKeys[V any](payload map[string]V) []string {
	keys := make([]string, 0, len(payload))
	for k := range payload {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

func writeCanonicalJSON(w io.Writer, value any) error {
	switch typed := value.(type) {
	case nil:
		_, err := io.WriteString(w, "null")
		return err
	case bool:
		var s string
		if typed {
			s = "true"
		} else {
			s = "false"
		}
		_, err := io.WriteString(w, s)
		return err
	case string:
		return encodeString(w, typed)
	case float64:
		_, err := io.WriteString(w, strconv.FormatFloat(typed, 'f', -1, 64))
		return err
	case map[string]any:
		if _, err := io.WriteString(w, "{"); err != nil {
			return err
		}
		for i, k := range sortedKeys(typed) {
			if i > 0 {
				if _, err := io.WriteString(w, ","); err != nil {
					return err
				}
			}
			if err := encodeString(w, k); err != nil {
				return err
			}
			if _, err := io.WriteString(w, ":"); err != nil {
				return err
			}
			if err := writeCanonicalJSON(w, typed[k]); err != nil {
				return err
			}
		}
		_, err := io.WriteString(w, "}")
		return err
	case []any:
		if _, err := io.WriteString(w, "["); err != nil {
			return err
		}
		for i, v := range typed {
			if i > 0 {
				if _, err := io.WriteString(w, ","); err != nil {
					return err
				}
			}
			if err := writeCanonicalJSON(w, v); err != nil {
				return err
			}
		}
		_, err := io.WriteString(w, "]")
		return err
	default:
		b, err := json.Marshal(typed)
		if err != nil {
			return err
		}
		_, err = w.Write(b)
		return err
	}
}

func encodeString(w io.Writer, s string) error {
	b, err := json.Marshal(s)
	if err != nil {
		return err
	}
	_, err = w.Write(b)
	return err
}

func shouldExcludeCacheField(key string, value any) bool {
	switch key {
	case "user", "stream_options":
		return true
	case "stream":
		stream, ok := value.(bool)
		return ok && !stream
	default:
		return false
	}
}

func shouldExcludeAnthropicCacheField(key string, value any) bool {
	switch key {
	case "metadata":
		return true
	case "stream":
		stream, ok := value.(bool)
		return ok && !stream
	default:
		return false
	}
}
