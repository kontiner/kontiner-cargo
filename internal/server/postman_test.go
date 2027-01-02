package server

import (
	"bytes"
	"encoding/json"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/getkin/kin-openapi/openapi3"
	"go.yaml.in/yaml/v3"
)

const postmanFile = "../../postman.json"

// postmanVariables are those of the collection, which fill in the paths and
// bodies. Some requests set those of IDs from their answer.
var postmanVariables = []postmanPair{
	{Key: "baseUrl", Value: "http://localhost:8080"}, {Key: "key", Value: ""},
	{Key: "tenant", Value: "toko"}, {Key: "project", Value: "shop"}, {Key: "environment", Value: "production"},
	{Key: "application", Value: "web"}, {Key: "database", Value: "data"},
	{Key: "deployment", Value: ""}, {Key: "operation", Value: ""}, {Key: "keyId", Value: ""}, {Key: "installation", Value: ""}, {Key: "state", Value: ""},
}

// postmanPaths are the variables for parameters that have another name.
var postmanPaths = map[string]string{"name": "tenant", "key": "keyId"}

const postmanQuota = `{"cpuMillis": 4000, "memoryMiB": 8192, "storageMiB": 51200, "boxes": 10, "instances": 20}`

// postmanBodies has one for each request that takes a body.
var postmanBodies = map[string]string{
	"createTenant":           `{"name": "{{tenant}}", "displayName": "Toko Siti", "quota": ` + postmanQuota + `}`,
	"updateTenant":           `{"displayName": "Toko Siti"}`,
	"connectTenant":          `{"useExisting": false}`,
	"setQuota":               postmanQuota,
	"setImageQuota":          `{"limitMiB": 10240}`,
	"createProject":          `{"name": "{{project}}", "displayName": "Shop"}`,
	"updateProject":          `{"displayName": "Shop"}`,
	"createEnvironment":      `{"name": "{{environment}}"}`,
	"createApplication":      `{"name": "{{application}}", "port": 8080, "healthPath": "/", "public": false}`,
	"updateApplication":      `{"replicas": 2}`,
	"rollBack":               `{"deployment": "{{deployment}}"}`,
	"setAutomaticDeploys":    `{"enabled": true}`,
	"changeSubdomain":        `{"subdomain": "my-shop"}`,
	"setCustomDomain":        `{"domain": "shop.example.org"}`,
	"connectSource":          `{"installationId": {{installation}}, "repository": "siti/shop", "branch": "main"}`,
	"changeVariables":        `{"set": [{"name": "GREETING", "value": "hello", "secret": false}, {"name": "API_TOKEN", "value": "change me", "secret": true}], "remove": []}`,
	"deploy":                 `{"image": "docker.io/nginxinc/nginx-unprivileged@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"}`,
	"createDatabase":         `{"name": "{{database}}", "application": "{{application}}"}`,
	"updateDatabase":         `{"memoryMiB": 1024}`,
	"linkGitHubInstallation": `{"state": "{{state}}", "code": "CODE-FROM-GITHUB"}`,
	"createKey":              `{"name": "CI", "role": "developer"}`,
}

// postmanSaves has the fields of answers that later requests use. None is a
// secret: Postman can send variables to its servers.
var postmanSaves = map[string][][2]string{
	"rollBack":               {{"deployment", "deployment.id"}, {"operation", "deployment.operation"}},
	"deploy":                 {{"deployment", "id"}, {"operation", "operation"}},
	"deleteApplication":      {{"operation", "id"}},
	"deleteDatabase":         {{"operation", "id"}},
	"beginGitHubLink":        {{"state", "state"}},
	"linkGitHubInstallation": {{"installation", "id"}},
	"createKey":              {{"keyId", "id"}},
}

type postmanPair struct {
	Key         string `json:"key"`
	Value       string `json:"value"`
	Description string `json:"description,omitempty"`
	Disabled    bool   `json:"disabled,omitempty"`
}

type postmanURL struct {
	Raw   string        `json:"raw"`
	Host  []string      `json:"host"`
	Path  []string      `json:"path"`
	Query []postmanPair `json:"query,omitempty"`
}

type postmanRequest struct {
	Method      string         `json:"method"`
	Header      []postmanPair  `json:"header"`
	Body        map[string]any `json:"body,omitempty"`
	URL         postmanURL     `json:"url"`
	Description string         `json:"description"`
}

type postmanItem struct {
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	Item        []postmanItem   `json:"item,omitempty"`
	Event       []any           `json:"event,omitempty"`
	Request     *postmanRequest `json:"request,omitempty"`
}

var pathParameterRE = regexp.MustCompile(`\{([a-z]+)\}`)

func postmanOf(t *testing.T, path, method string, item *openapi3.PathItem, op *openapi3.Operation) postmanItem {
	t.Helper()
	path = pathParameterRE.ReplaceAllStringFunc(path, func(p string) string {
		name := strings.Trim(p, "{}")
		if other := postmanPaths[name]; other != "" {
			name = other
		}
		if !slices.ContainsFunc(postmanVariables, func(v postmanPair) bool { return v.Key == name }) {
			t.Errorf("%s: no variable %s", path, name)
		}
		return "{{" + name + "}}"
	})
	r := &postmanRequest{Method: method, Header: []postmanPair{}, URL: postmanURL{
		Raw: "{{baseUrl}}" + path, Host: []string{"{{baseUrl}}"}, Path: strings.Split(path[1:], "/")}}
	for _, p := range append(slices.Clone(op.Parameters), item.Parameters...) {
		p := p.Value
		switch {
		case p.Name == "Idempotency-Key":
			r.Header = append(r.Header, postmanPair{Key: p.Name, Value: "{{$guid}}"})
		case p.In == "header":
			r.Header = append(r.Header, postmanPair{Key: p.Name, Description: strings.TrimSpace(p.Description), Disabled: true})
		case p.In == "query":
			value := ""
			if p.Schema.Value.Type.Is("boolean") {
				value = "true" // used only once somebody turns it on
			}
			r.URL.Query = append(r.URL.Query, postmanPair{Key: p.Name, Value: value, Description: strings.TrimSpace(p.Description), Disabled: true})
		}
	}
	if op.RequestBody != nil {
		body := postmanBodies[op.OperationID]
		if body == "" {
			t.Errorf("%s needs a body in postmanBodies", op.OperationID)
			return postmanItem{}
		}
		filled := strings.ReplaceAll(body, "{{installation}}", "1")
		for _, v := range postmanVariables {
			filled = strings.ReplaceAll(filled, "{{"+v.Key+"}}", v.Value)
		}
		var v any
		if err := json.Unmarshal([]byte(filled), &v); err != nil {
			t.Fatalf("%s: %v", op.OperationID, err)
		}
		if err := op.RequestBody.Value.Content.Get("application/json").Schema.Value.VisitJSON(v); err != nil {
			t.Errorf("%s: the body is not as described: %v", op.OperationID, err)
		}
		r.Header = append(r.Header, postmanPair{Key: "Content-Type", Value: "application/json"})
		r.Body = map[string]any{"mode": "raw", "raw": body, "options": map[string]any{"raw": map[string]string{"language": "json"}}}
	}
	var roles []string
	for _, role := range op.Extensions["x-roles"].([]any) {
		roles = append(roles, role.(string))
	}
	r.Description = strings.TrimSpace(op.Description + "\n\nRoles: " + strings.Join(roles, ", "))
	out := postmanItem{Name: op.Summary, Request: r}
	if saves := postmanSaves[op.OperationID]; saves != nil {
		script := []string{"if (pm.response.code < 300) {", "  const answer = pm.response.json();"}
		for _, s := range saves {
			script = append(script, `  pm.collectionVariables.set("`+s[0]+`", answer.`+s[1]+`);`)
		}
		out.Event = []any{map[string]any{"listen": "test", "script": map[string]any{"type": "text/javascript", "exec": append(script, "}")}}}
	}
	return out
}

// TestPostman keeps the collection as the description is. "make postman"
// writes it.
func TestPostman(t *testing.T) {
	d := describe()
	if d.err != nil {
		t.Fatal(d.err)
	}
	// The order of the description, which the loader forgets.
	var order struct {
		Paths yaml.Node
	}
	if err := yaml.Unmarshal(openAPI, &order); err != nil {
		t.Fatal(err)
	}
	folders := make([]postmanItem, 0, len(d.doc.Tags))
	requests := 0
	for _, tag := range d.doc.Tags {
		f := postmanItem{Name: tag.Name, Description: strings.TrimSpace(tag.Description)}
		for i := 0; i < len(order.Paths.Content); i += 2 {
			path := order.Paths.Content[i].Value
			item := d.doc.Paths.Value(path)
			for _, method := range []string{"GET", "POST", "PUT", "PATCH", "DELETE"} {
				if op := item.GetOperation(method); op != nil && op.Tags[0] == tag.Name {
					f.Item = append(f.Item, postmanOf(t, path, method, item, op))
					requests++
				}
			}
		}
		if len(f.Item) > 0 {
			folders = append(folders, f)
		}
	}
	all := 0
	for _, item := range d.doc.Paths.Map() {
		all += len(item.Operations())
	}
	if requests != all {
		t.Errorf("%d requests of %d", requests, all)
	}

	var got bytes.Buffer
	enc := json.NewEncoder(&got)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(map[string]any{
		"info": map[string]string{"name": d.doc.Info.Title, "description": strings.TrimSpace(d.doc.Info.Description),
			"schema": "https://schema.getpostman.com/json/collection/v2.1.0/collection.json"},
		"auth":     map[string]any{"type": "bearer", "bearer": []any{map[string]string{"key": "token", "value": "{{key}}", "type": "string"}}},
		"variable": postmanVariables,
		"item":     folders,
	}); err != nil {
		t.Fatal(err)
	}
	if os.Getenv("KONTINER_CARGO_WRITE_POSTMAN") != "" {
		if err := os.WriteFile(postmanFile, got.Bytes(), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if have, err := os.ReadFile(postmanFile); err != nil || !bytes.Equal(have, got.Bytes()) {
		t.Errorf("postman.json is not as openapi.yaml says: run make postman (%v)", err)
	}
}
