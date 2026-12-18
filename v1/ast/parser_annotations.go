package ast

import (
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"go.yaml.in/yaml/v3"
)

const emailPrefix, emailSuffix = "<", ">"

var (
	errInvalidSchemaRef       = errors.New("invalid schema reference")
	errAuthorEmpty            = errors.New("author is an empty string")
	errInvalidDocRef          = errors.New("invalid document reference")
	errRefURLEmpty            = errors.New("ref URL may not be empty string")
	errInvalidRelatedResource = errors.New("invalid related resource value, must be string or map")
	errRefValueRequired       = errors.New("'ref' value required in object")
	errNameEmailRequired      = errors.New("'name' and/or 'email' values required in object")
	errInvalidAuthor          = errors.New("invalid author value, must be string or map")

	consecutiveWhitespace = regexp.MustCompile(`\s+`)
)

func (a *Annotations) UnmarshalYAML(node *yaml.Node) (err error) {
	if node.Kind != yaml.MappingNode {
		return fmt.Errorf("expected annotations as map, got %v", asRegoType(node.Kind))
	}

	var key string
	for i, entry := range node.Content {
		if entry.Kind == yaml.ScalarNode && i%2 == 0 {
			key = entry.Value
			continue
		}
		switch key {
		case "title":
			a.Title = entry.Value
		case "description":
			a.Description = entry.Value
		case "entrypoint":
			if a.Entrypoint, err = strconv.ParseBool(entry.Value); err != nil {
				err = fmt.Errorf("invalid entrypoint value %q: %w", entry.Value, err)
			}
		case "scope":
			a.Scope = entry.Value
		case "organizations":
			a.Organizations, err = decodeOrganizations(entry)
		case "authors":
			if a.Authors, err = prepareArray("authors", entry, a.Authors); err == nil {
				err = decodeArray(entry, a.Authors)
			}
		case "related_resources":
			if a.RelatedResources, err = prepareArray("related_resources", entry, a.RelatedResources); err == nil {
				err = decodeArray(entry, a.RelatedResources)
			}
		case "schemas":
			if a.Schemas, err = prepareArray("schemas", entry, a.Schemas); err == nil {
				err = decodeArray(entry, a.Schemas)
			}
		case "compile":
			a.Compile = &CompileAnnotation{}
			err = a.Compile.UnmarshalYAML(entry)
		case "labels":
			a.Labels, err = decodeMapStringAny("labels", entry, a.Labels)
		case "custom":
			a.Custom, err = decodeMapStringAny("custom", entry, a.Custom)
		}

		if err != nil {
			return err
		}
	}

	return nil
}

func (c *CompileAnnotation) UnmarshalYAML(node *yaml.Node) (err error) {
	if node.Kind != yaml.MappingNode {
		return fmt.Errorf("expected compile as map, got %v", asRegoType(node.Kind))
	}

	var key string
	for i, entry := range node.Content {
		if entry.Kind == yaml.ScalarNode && i%2 == 0 {
			key = entry.Value
			continue
		}
		switch key {
		case "unknowns":
			if entry.Kind != yaml.SequenceNode {
				return fmt.Errorf("expected unknowns as array, got %v", asRegoType(entry.Kind))
			}
			if len(entry.Content) > 0 {
				c.Unknowns = make([]Ref, len(entry.Content))
				for i, item := range entry.Content {
					if c.Unknowns[i], err = parseRef(item.Value, false); err != nil {
						return fmt.Errorf("invalid unknown reference %q: %w", item.Value, err)
					}
				}
			}
		case "mask_rule":
			if c.MaskRule, err = parseRef(entry.Value, false); err != nil {
				return fmt.Errorf("invalid mask_rule annotation %q: %w", entry.Value, err)
			}
		}
	}

	return nil
}

func (s *SchemaAnnotation) UnmarshalYAML(node *yaml.Node) (err error) {
	if node.Kind != yaml.MappingNode {
		return fmt.Errorf("expected schema as map, got %v", asRegoType(node.Kind))
	}

	var key string
	for i, entry := range node.Content {
		if entry.Kind == yaml.ScalarNode && i%2 == 0 {
			key = entry.Value
			continue
		}
		if s.Path, err = parseRef(key, false); err != nil {
			return errInvalidDocRef
		}
		// parse value either as ref to a schema or an inlined JSON schema object
		switch entry.Kind {
		case yaml.ScalarNode:
			if s.Schema, err = parseRef(entry.Value, true); err != nil {
				return fmt.Errorf("invalid schema reference %q: %w", entry.Value, err)
			}
		case yaml.MappingNode:
			var raw map[string]any
			if err := entry.Decode(&raw); err != nil {
				return fmt.Errorf("invalid schema definition: %w", err)
			}
			w, err := convertMapKeys(raw, nil)
			if err != nil {
				return fmt.Errorf("invalid schema definition: %w", err)
			}
			s.Definition = &w
		default:
			return fmt.Errorf("invalid schema attribute %q", key)
		}
	}

	return nil
}

func (rr *RelatedResourceAnnotation) UnmarshalYAML(node *yaml.Node) (err error) {
	switch node.Kind {
	case yaml.ScalarNode:
		if node.Value == "" {
			return errRefURLEmpty
		}
		u, err := url.Parse(node.Value)
		if err != nil {
			return err
		}
		rr.Ref = *u
	case yaml.MappingNode:
		var key string
		for i, entry := range node.Content {
			if entry.Kind == yaml.ScalarNode && i%2 == 0 {
				key = entry.Value
				continue
			}
			switch key {
			case "ref":
				if u, err := url.Parse(entry.Value); err == nil {
					rr.Ref = *u
				}
			case "description":
				rr.Description = entry.Value
			}
		}
	default:
		return errInvalidRelatedResource
	}

	if rr.Ref == (url.URL{}) {
		return errRefValueRequired
	}

	return nil
}

func (a *AuthorAnnotation) UnmarshalYAML(node *yaml.Node) (err error) {
	// node can be either:
	// - a scalar string representing the author's name
	// - a scalar string representing the author's name and email in the format "name <email>"
	// - a mapping node of name and email attributes
	switch node.Kind {
	case yaml.ScalarNode:
		if err = a.parseAuthorString(node.Value); err != nil {
			return err
		}
	case yaml.MappingNode:
		var key string
		for i, entry := range node.Content {
			if entry.Kind == yaml.ScalarNode && i%2 == 0 {
				key = entry.Value
				continue
			}
			switch key {
			case "name":
				a.Name = entry.Value
			case "email":
				a.Email = entry.Value
			}
		}
		if a.Name == "" && a.Email == "" {
			return errNameEmailRequired
		}
	default:
		return errInvalidAuthor
	}

	return nil
}

// parseAuthor parses a string into an AuthorAnnotation. If the last word of the input string is enclosed within <>,
// it is extracted as the author's email. The email may not contain whitelines, as it then will be interpreted as
// multiple words.
func (a *AuthorAnnotation) parseAuthorString(s string) error {
	if s = strings.TrimSpace(s); s == "" {
		return errAuthorEmpty
	}

	if idx := strings.LastIndex(s, emailPrefix); idx != -1 && strings.HasSuffix(s, emailSuffix) {
		if email := strings.TrimSpace(s[idx+1 : len(s)-1]); strings.ContainsAny(email, "\n\r\t ") || email == "" {
			a.Name = strings.TrimSuffix(consecutiveWhitespace.ReplaceAllString(s, " "), " <>")
		} else if a.Email = email; idx > 0 {
			a.Name = consecutiveWhitespace.ReplaceAllString(strings.TrimSpace(s[:idx]), " ")
		}

		return nil
	}
	a.Name = consecutiveWhitespace.ReplaceAllString(s, " ")
	return nil
}

func decodeOrganizations(node *yaml.Node) (ret []string, err error) {
	if node.Kind != yaml.SequenceNode {
		return nil, fmt.Errorf("expected organizations as array, got %v", asRegoType(node.Kind))
	}
	ret = make([]string, len(node.Content))
	for i, item := range node.Content {
		ret[i] = item.Value
	}

	return ret, nil
}

func decodeArray[T yaml.Unmarshaler](node *yaml.Node, out []T) (err error) {
	for i, entry := range node.Content {
		if err = out[i].UnmarshalYAML(entry); err != nil {
			return err
		}
	}
	return nil
}

func prepareArray[T any](name string, node *yaml.Node, out []*T) ([]*T, error) {
	if node.Kind != yaml.SequenceNode {
		// TODO: Apparently a breaking change?
		return nil, fmt.Errorf("expected %s as array, got %v", name, asRegoType(node.Kind))
	}
	if l := len(node.Content); l > 0 {
		if out == nil {
			out = make([]*T, l)
		}
		for i := range l {
			out[i] = new(T)
		}
	}
	return out, nil
}

func convertMapKeys(x any, path []string) (any, error) {
	var err error
	switch t := x.(type) {
	case map[any]any:
		result := make(map[string]any, len(t))
		for k, v := range t {
			str, ok := k.(string)
			if !ok {
				return nil, fmt.Errorf("invalid map key type(s): %v", strings.Join(path, "/"))
			}
			if result[str], err = convertMapKeys(v, append(path, str)); err != nil {
				return nil, err
			}
		}
		return result, nil
	case []any:
		for i := range t {
			if t[i], err = convertMapKeys(t[i], append(path, strconv.Itoa(i))); err != nil {
				return nil, err
			}
		}
		return x, nil
	default:
		return t, nil
	}
}

func decodeMapStringAny(name string, node *yaml.Node, dest map[string]any) (_ map[string]any, err error) {
	if node.Kind != yaml.MappingNode {
		return nil, fmt.Errorf("expected %s as map, got %v", name, asRegoType(node.Kind))
	}

	if dest == nil {
		dest = make(map[string]any, len(node.Content)/2)
	}

	var key string
	for i, entry := range node.Content {
		if entry.Kind == yaml.ScalarNode && i%2 == 0 {
			key = entry.Value
			continue
		}

		var val any
		if err = entry.Decode(&val); err != nil {
			return nil, err
		}

		if dest[key], err = convertMapKeys(val, nil); err != nil {
			return nil, err
		}
	}

	return dest, nil
}

func asRegoType(kind yaml.Kind) string {
	switch kind {
	case yaml.ScalarNode:
		return "string"
	case yaml.MappingNode:
		return "object"
	case yaml.SequenceNode:
		return "array"
	default:
		return "unknown"
	}
}

func parseRef(path string, schema bool) (Ref, error) {
	if isSimpleRef(path) {
		return parseRefSimple(path), nil
	}
	if schema {
		return ParseSchemaRef(path)
	}

	return ParseRef(path)
}

func isSimpleRef(path string) bool {
	for _, r := range path {
		if r >= '0' && r <= '9' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r == '_' || r == '.' {
			continue
		}
		return false
	}
	return true
}

func parseRefSimple(path string) Ref {
	terms := make([]*Term, 0, strings.Count(path, ".")+1)
	before, after, found := strings.Cut(path, ".")

	switch before {
	case "data":
		terms = append(terms, DefaultRootDocument)
	case "input":
		terms = append(terms, InputRootDocument)
	case "schema":
		terms = append(terms, SchemaRootDocument)
	default:
		terms = append(terms, VarTerm(before))
	}

	for found {
		before, after, found = strings.Cut(after, ".")
		terms = append(terms, InternedTerm(before))
	}

	return Ref(terms)
}
