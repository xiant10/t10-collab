package types

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"net/url"
	"slices"
	"strings"
	"unicode/utf8"
)

// KindLink is a field kind only a workflow stage's outputs take: a URL with an
// optional title, such as a pull request.
const KindLink = "link"

const (
	// MaxOutputs is the most fields a stage's outputs declare.
	MaxOutputs = 12
	// maxOutputValue caps a string output and a link's URL and title.
	maxOutputValue = 2000
)

// Outputs are what a workflow stage owes when its holder passes it: fields in
// the form item types use, plus link, and which of them a pass must fill. See
// docs/workflows.md.
type Outputs struct {
	Fields
	Required []string `json:"required"`
}

// UnmarshalJSON reads the fields as Fields does, keeping their order, and the
// required keys beside them.
func (o *Outputs) UnmarshalJSON(data []byte) error {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	o.Required = nil
	if req, ok := raw["required"]; ok {
		if err := json.Unmarshal(req, &o.Required); err != nil {
			return fmt.Errorf("%w: required must be a list of keys", ErrInvalid)
		}
		delete(raw, "required")
	}
	// The rest is Fields, which refuses keys it doesn't know. Properties are
	// copied as written, so their order survives.
	var buf bytes.Buffer
	buf.WriteByte('{')
	for i, key := range slices.Sorted(maps.Keys(raw)) {
		if i > 0 {
			buf.WriteByte(',')
		}
		k, _ := json.Marshal(key)
		buf.Write(k)
		buf.WriteByte(':')
		buf.Write(raw[key])
	}
	buf.WriteByte('}')
	return o.Fields.UnmarshalJSON(buf.Bytes())
}

// MarshalJSON writes the fields and required keys as one object.
func (o Outputs) MarshalJSON() ([]byte, error) {
	required := o.Required
	if required == nil {
		required = []string{}
	}
	return json.Marshal(struct {
		Type       string           `json:"type"`
		Properties map[string]Field `json:"properties"`
		Order      []string         `json:"order"`
		Required   []string         `json:"required"`
	}{o.Type, o.Properties, o.Order, required})
}

// Empty reports that a stage owes nothing.
func (o *Outputs) Empty() bool { return o == nil || len(o.Properties) == 0 }

// Validate checks outputs as a work group owner saves them, with the checks item
// types' fields get, at most MaxOutputs of them, and link allowed.
func (o *Outputs) Validate() error {
	if len(o.Properties) > MaxOutputs {
		return invalid("at most %d outputs", MaxOutputs)
	}
	links := map[string]Field{}
	for key, f := range o.Properties {
		if f.Type == KindLink {
			if f.MaxLength != 0 || len(f.Enum) > 0 {
				return invalid("output %s: a link takes no maxLength or enum", key)
			}
			links[key] = f
			o.Properties[key] = Field{Type: KindString, Title: f.Title}
		}
	}
	err := o.Fields.validate()
	maps.Copy(o.Properties, links)
	if err != nil {
		return err
	}
	for key, f := range o.Properties {
		if f.Type == KindString && f.MaxLength > maxOutputValue {
			return invalid("output %s: maxLength must be at most %d", key, maxOutputValue)
		}
	}
	seen := map[string]bool{}
	for _, key := range o.Required {
		if _, ok := o.Properties[key]; !ok || seen[key] {
			return invalid("required must name each output once")
		}
		seen[key] = true
	}
	if o.Required == nil {
		o.Required = []string{}
	}
	return nil
}

// LinkValue is a link output's value.
type LinkValue struct {
	URL   string `json:"url"`
	Title string `json:"title,omitempty"`
}

// Check checks a pass's output against the stage's outputs. It returns the
// output as stored, a link as {url, title} even when given as a bare URL, and
// for each field that doesn't do, why: missing, invalid or unknown.
func (o *Outputs) Check(output map[string]any) (map[string]any, map[string]string) {
	problems := map[string]string{}
	clean := map[string]any{}
	if o == nil {
		o = &Outputs{}
	}
	for key, value := range output {
		f, ok := o.Properties[key]
		switch {
		case !ok:
			problems[key] = "unknown"
		case value == nil:
		case f.Type == KindLink:
			link, ok := checkLink(value)
			if !ok {
				problems[key] = "invalid"
				continue
			}
			clean[key] = link
		default:
			if err := f.check(value); err != nil {
				problems[key] = "invalid"
				continue
			}
			clean[key] = value
		}
	}
	for _, key := range o.Required {
		if _, ok := clean[key]; !ok && problems[key] == "" {
			problems[key] = "missing"
		}
	}
	return clean, problems
}

func checkLink(value any) (map[string]any, bool) {
	var link LinkValue
	switch v := value.(type) {
	case string:
		link.URL = v
	case map[string]any:
		u, _ := v["url"].(string)
		title, okTitle := v["title"].(string)
		if _, has := v["title"]; has && !okTitle {
			return nil, false
		}
		for k := range v {
			if k != "url" && k != "title" {
				return nil, false
			}
		}
		link.URL, link.Title = u, title
	default:
		return nil, false
	}
	link.URL, link.Title = strings.TrimSpace(link.URL), strings.TrimSpace(link.Title)
	u, err := url.Parse(link.URL)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || len(link.URL) > maxOutputValue ||
		utf8.RuneCountInString(link.Title) > maxOutputValue {
		return nil, false
	}
	out := map[string]any{"url": link.URL}
	if link.Title != "" {
		out["title"] = link.Title
	}
	return out, true
}
