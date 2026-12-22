package courier

import (
	"encoding/json"
	"os"
	"reflect"
	"sort"
	"strings"
	"testing"
)

// The types mirror the API's OpenAPI description, checked in from
// https://courier.appleby.cloud/v1/openapi.json as testdata/openapi.json
// (refresh it with `dev spec`). This fails when a field is renamed, added
// or dropped on either side, so the client can't drift from the API.

// specSchemas maps each schema to the Go type that mirrors it, with the
// spec fields the type deliberately leaves out (and why).
var specSchemas = []struct {
	schema string
	typ    any
	skip   []string
}{
	{"SendRequest", Message{}, nil},
	{"Recipient", Recipient{}, nil},
	{"Personalization", Personalization{}, nil},
	{"Attachment", Attachment{}, nil},
	{"SendResult", SendResult{}, nil},
	{"SentMessage", SentMessage{}, nil},
	{"Validation", Validation{}, nil},
	{"App", App{}, nil},
	{"Event", EventData{}, nil},
	{"Message", MessageRecord{}, nil},
	{"Body", Body{}, nil},
	{"SuppressedAddress", SuppressedAddress{}, nil},
	{"SendRequest.tracking", Tracking{}, nil},
}

type schema struct {
	Properties map[string]json.RawMessage `json:"properties"`
	Required   []string                   `json:"required"`
}

func loadSpec(t *testing.T) map[string]schema {
	t.Helper()
	b, err := os.ReadFile("testdata/openapi.json")
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		OpenAPI    string `json:"openapi"`
		Components struct {
			Schemas map[string]schema `json:"schemas"`
		} `json:"components"`
	}
	if err := json.Unmarshal(b, &doc); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(doc.OpenAPI, "3.1") {
		t.Fatalf("openapi %q", doc.OpenAPI)
	}
	return doc.Components.Schemas
}

// jsonFields is a struct's JSON names, and which are omitempty.
func jsonFields(v any) map[string]bool {
	out := map[string]bool{}
	rt := reflect.TypeOf(v)
	for i := 0; i < rt.NumField(); i++ {
		tag := rt.Field(i).Tag.Get("json")
		name, opts, _ := strings.Cut(tag, ",")
		if name == "-" || !rt.Field(i).IsExported() {
			continue
		}
		out[name] = strings.Contains(opts, "omitempty")
	}
	return out
}

func TestTypesMatchSpec(t *testing.T) {
	schemas := loadSpec(t)
	// Inline schemas the types mirror too.
	var tracking schema
	if err := json.Unmarshal(schemas["SendRequest"].Properties["tracking"], &tracking); err != nil {
		t.Fatalf("SendRequest.tracking: %v", err)
	}
	schemas["SendRequest.tracking"] = tracking
	for _, m := range specSchemas {
		t.Run(m.schema, func(t *testing.T) {
			s, ok := schemas[m.schema]
			if !ok {
				t.Fatalf("schema %s is not in the spec", m.schema)
			}
			fields := jsonFields(m.typ)
			skip := map[string]bool{}
			for _, f := range m.skip {
				skip[f] = true
			}
			var missing, extra []string
			for p := range s.Properties {
				if _, ok := fields[p]; !ok && !skip[p] {
					missing = append(missing, p)
				}
			}
			for f := range fields {
				if _, ok := s.Properties[f]; !ok {
					extra = append(extra, f)
				}
			}
			sort.Strings(missing)
			sort.Strings(extra)
			if len(missing) > 0 {
				t.Errorf("%T lacks spec fields %v", m.typ, missing)
			}
			if len(extra) > 0 {
				t.Errorf("%T has fields the spec doesn't: %v", m.typ, extra)
			}
		})
	}
}

// Request types must not omit a field the API requires.
func TestRequiredRequestFieldsAlwaysSent(t *testing.T) {
	schemas := loadSpec(t)
	for _, m := range []struct {
		schema string
		typ    any
	}{{"Recipient", Recipient{}}, {"Personalization", Personalization{}}, {"Attachment", Attachment{}}} {
		fields := jsonFields(m.typ)
		for _, r := range schemas[m.schema].Required {
			if fields[r] {
				t.Errorf("%T.%s is required by the API but omitempty", m.typ, r)
			}
		}
	}
}

// The error codes the sentinels name are the API's.
func TestSentinelCodesInSpec(t *testing.T) {
	b, err := os.ReadFile("testdata/openapi.json")
	if err != nil {
		t.Fatal(err)
	}
	for _, code := range []string{"suppressed", "rate_limited", "daily_limit"} {
		if !strings.Contains(string(b), `"`+code+`"`) && !strings.Contains(string(b), "`"+code+"`") {
			t.Errorf("spec doesn't mention error code %s", code)
		}
	}
}
