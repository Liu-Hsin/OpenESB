package syncproxy

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"
)

type transformRules struct {
	RequestMap  map[string]string `json:"request_map"`
	ResponseMap map[string]string `json:"response_map"`
}

func transformJSON(body []byte, contentType, ruleJSON string, request bool) ([]byte, error) {
	if !strings.Contains(strings.ToLower(contentType), "application/json") {
		return body, nil
	}
	var rules transformRules
	decoder := json.NewDecoder(strings.NewReader(ruleJSON))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&rules); err != nil {
		return nil, fmt.Errorf("decode transform rule: %w", err)
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		if err == nil {
			err = errors.New("multiple transform rules")
		}
		return nil, err
	}
	if len(rules.RequestMap) == 0 && len(rules.ResponseMap) == 0 {
		return nil, errors.New("transform rule contains no field mappings")
	}
	mappings := rules.ResponseMap
	if request {
		mappings = rules.RequestMap
	}
	if len(mappings) == 0 {
		return body, nil
	}
	var value any
	jsonDecoder := json.NewDecoder(bytes.NewReader(body))
	jsonDecoder.UseNumber()
	if err := jsonDecoder.Decode(&value); err != nil {
		return nil, fmt.Errorf("decode JSON body: %w", err)
	}
	var trailing any
	if err := jsonDecoder.Decode(&trailing); err != io.EOF {
		if err == nil {
			err = errors.New("multiple JSON values")
		}
		return nil, err
	}
	object, ok := value.(map[string]any)
	if !ok {
		return nil, errors.New("JSON body must be an object")
	}
	keys := make([]string, 0, len(mappings))
	for source := range mappings {
		keys = append(keys, source)
	}
	sort.Strings(keys)
	type pendingMapping struct {
		destination string
		value       any
	}
	pending := make([]pendingMapping, 0, len(keys))
	for _, source := range keys {
		destination := mappings[source]
		if !validTransformPath(source) || !validTransformPath(destination) {
			return nil, errors.New("transform paths must not be empty")
		}
		if mapped, ok := getPath(object, source); ok {
			pending = append(pending, pendingMapping{destination, mapped})
			deletePath(object, source)
		}
	}
	for _, mapping := range pending {
		if err := setPath(object, mapping.destination, mapping.value); err != nil {
			return nil, err
		}
	}
	var buffer bytes.Buffer
	encoder := json.NewEncoder(&buffer)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(object); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(buffer.Bytes(), []byte("\n")), nil
}

func validTransformPath(path string) bool {
	if path == "" {
		return false
	}
	for _, part := range strings.Split(path, ".") {
		if part == "" {
			return false
		}
	}
	return true
}

func getPath(root map[string]any, path string) (any, bool) {
	var current any = root
	for _, part := range strings.Split(path, ".") {
		object, ok := current.(map[string]any)
		if !ok {
			return nil, false
		}
		current, ok = object[part]
		if !ok {
			return nil, false
		}
	}
	return current, true
}

func deletePath(root map[string]any, path string) {
	parts := strings.Split(path, ".")
	current := root
	for _, part := range parts[:len(parts)-1] {
		next, ok := current[part].(map[string]any)
		if !ok {
			return
		}
		current = next
	}
	delete(current, parts[len(parts)-1])
}

func setPath(root map[string]any, path string, value any) error {
	parts := strings.Split(path, ".")
	current := root
	for _, part := range parts[:len(parts)-1] {
		if part == "" {
			return errors.New("transform path contains an empty component")
		}
		next, ok := current[part]
		if !ok {
			created := make(map[string]any)
			current[part] = created
			current = created
			continue
		}
		object, ok := next.(map[string]any)
		if !ok {
			return fmt.Errorf("transform destination %q conflicts with a scalar", path)
		}
		current = object
	}
	last := parts[len(parts)-1]
	if last == "" {
		return errors.New("transform path contains an empty component")
	}
	current[last] = value
	return nil
}
