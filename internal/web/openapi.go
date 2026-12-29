package web

import (
	"fmt"
	"net/http"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/BartolottiLuca/plantation/internal/care"
	"github.com/BartolottiLuca/plantation/internal/domain"
	"github.com/BartolottiLuca/plantation/internal/species"
	"github.com/google/uuid"
)

// apiDocumentBody is the OpenAPI document, which is not described in itself.
type apiDocumentBody map[string]any

func (s *Server) apiDocument(*apiCall, nothing) (apiDocumentBody, error) { return s.document(), nil }

type object = map[string]any

const apiDescription = `Everything a person can do on the pages of Sillgrove, but signing in, as JSON.

Send every body as application/json, and nothing in it that is not described here. An instant is RFC 3339, a day is YYYY-MM-DD in the household's timezone. What is absent is null. PUT replaces the whole of what it names, so a property that is left out becomes null.`

// openAPI describes routes in OpenAPI 3.1.
func openAPI(routes []apiRoute) apiDocumentBody {
	d := &document{schemas: object{}, types: map[string]reflect.Type{}}
	paths := object{}
	for _, r := range routes {
		path, ok := paths[r.path()].(object)
		if !ok {
			path = object{}
			paths[r.path()] = path
		}
		path[strings.ToLower(r.method())] = d.operation(r)
	}
	failure := object{
		"description": "Refused, or failed. The status goes with error.code.",
		"content":     jsonContent(d.schema(reflect.TypeFor[apiError](), leaving)),
	}
	return apiDocumentBody{
		"openapi": "3.1.0",
		"info":    object{"title": "Sillgrove", "version": "1", "description": apiDescription},
		"servers": []any{object{"url": apiPrefix}},
		"paths":   paths,
		"components": object{
			"schemas":   d.schemas,
			"responses": object{"Failure": failure},
			"securitySchemes": object{
				"session": object{
					"type": "apiKey", "in": "cookie", "name": "__Host-" + sessionCookie,
					"description": "What signing in on the pages sets. Not needed while sign-in is off. Over plain http its name has no __Host-.",
				},
				"householdToken": object{
					"type": "http", "scheme": "bearer",
					"description": "One of the household's tokens. It can post readings and do nothing else.",
				},
			},
		},
	}
}

func jsonContent(schema object) object {
	return object{"application/json": object{"schema": schema}}
}

// heading says which way a value goes. What we send always has every property;
// what we are sent may leave out one that can be null.
type heading int

const (
	arriving heading = iota
	leaving
)

type document struct {
	schemas object
	types   map[string]reflect.Type // which has taken a name
}

var pathParam = regexp.MustCompile(`\{(\w+)\}`)

func (d *document) operation(r apiRoute) object {
	op := object{"operationId": r.Name, "summary": r.Summary}
	switch r.Who {
	case forAnyone:
		op["security"] = []any{}
	case forScript:
		op["security"] = []any{object{"householdToken": []any{}}}
	default:
		op["security"] = []any{object{"session": []any{}}}
	}

	var params []any
	for _, m := range pathParam.FindAllStringSubmatch(r.path(), -1) {
		schema := object{"type": "string", "format": "uuid"}
		if m[1] == "slug" || m[1] == "draft" {
			schema = object{"type": "string"}
		}
		params = append(params, object{"name": m[1], "in": "path", "required": true, "schema": schema})
	}
	for _, q := range r.Query {
		params = append(params, object{
			"name": q.Name, "in": "query", "description": q.Doc,
			"schema": object{"type": "integer", "minimum": q.Min, "maximum": q.Max, "default": q.Or},
		})
	}
	if r.writes() && (r.Who == forHousehold || r.Who == forPerson) {
		params = append(params, object{
			"name": householdHeader, "in": "header", "schema": object{"type": "string", "format": "uuid"},
			"description": "The household this change is meant for. When it is no longer the one requests act for, nothing changes and the answer is 409.",
		})
	}
	if params != nil {
		op["parameters"] = params
	}
	if r.Do.in != nothingType {
		op["requestBody"] = object{"required": true, "content": jsonContent(d.schema(r.Do.in, arriving))}
	}

	responses := object{"default": object{"$ref": "#/components/responses/Failure"}}
	for _, status := range []int{r.status(), r.OrStatus} {
		if status == 0 {
			continue
		}
		answer := object{"description": http.StatusText(status)}
		if r.Do.out == reflect.TypeFor[apiDocumentBody]() {
			answer["content"] = jsonContent(object{"type": "object"})
		} else if r.Do.out != nothingType {
			answer["content"] = jsonContent(d.schema(r.Do.out, leaving))
		}
		responses[strconv.Itoa(status)] = answer
	}
	op["responses"] = responses
	return op
}

func values[T ~string](list ...T) []any {
	out := make([]any, len(list))
	for i, v := range list {
		out[i] = string(v)
	}
	return out
}

// closed is the string types that hold one of a few values. schema refuses a
// named string type that is not here, so a new one cannot go undescribed.
var closed = map[reflect.Type][]any{
	reflect.TypeFor[domain.Location]():      values(domain.Indoor, domain.Outdoor),
	reflect.TypeFor[domain.TaskKind]():      values(domain.TaskKinds()...),
	reflect.TypeFor[domain.SubstrateKind](): values(domain.Peat, domain.Cactus, domain.Coir),
	reflect.TypeFor[domain.SpeciesOrigin](): values(domain.OriginAI, domain.OriginManual, domain.OriginSeed),
	reflect.TypeFor[domain.RoomSource]():    values(domain.RoomPreset, domain.RoomTado, domain.RoomPosted),
	reflect.TypeFor[care.Status]():          values(care.StatusOverdue, care.StatusDueToday, care.StatusUpcoming),
	reflect.TypeFor[species.Confidence]():   values(species.ConfidenceHigh, species.ConfidenceMedium, species.ConfidenceLow),
	reflect.TypeFor[apiDraftState]():        values(stateMatched, statePending, stateSaved, stateNeedsReview, stateExists, stateFailed),
	reflect.TypeFor[refusalCode](): values(codeMalformed, codeSignedOut, codeForbidden, codeCrossSite, codeNoHousehold, codeNotFound,
		codeConflict, codeHouseholdChanged, codeNotJSON, codeInvalid, codeRateLimited, codeInternal, codeUnavailable),
}

func (d *document) schema(t reflect.Type, way heading) object {
	switch t {
	case reflect.TypeFor[uuid.UUID]():
		return object{"type": "string", "format": "uuid"}
	case reflect.TypeFor[domain.Date]():
		return object{"type": "string", "format": "date"}
	case reflect.TypeFor[time.Time]():
		return object{"type": "string", "format": "date-time"}
	case reflect.TypeFor[time.Month]():
		return object{"type": "integer", "minimum": 1, "maximum": 12}
	}
	switch t.Kind() {
	case reflect.Pointer:
		return nullable(d.schema(t.Elem(), way))
	case reflect.Bool:
		return object{"type": "boolean"}
	case reflect.Int:
		return object{"type": "integer"}
	case reflect.Float64:
		return object{"type": "number"}
	case reflect.String:
		if t == reflect.TypeFor[string]() {
			return object{"type": "string"}
		}
		if closed[t] == nil {
			panic(fmt.Sprintf("web: the values of %s are not listed for the API document", t))
		}
		return d.component(t, t.Name(), func() object { return object{"type": "string", "enum": closed[t]} })
	case reflect.Slice:
		return object{"type": "array", "items": d.schema(t.Elem(), way)}
	case reflect.Map:
		return object{"type": "object", "additionalProperties": d.schema(t.Elem(), way)}
	case reflect.Struct:
		if strings.Contains(t.Name(), "[") {
			return d.properties(t, way)
		}
		name := t.Name()
		if way == arriving && !strings.HasPrefix(name, "new") && !strings.HasSuffix(name, "Input") {
			name += "Input"
		}
		return d.component(t, name, func() object { return d.properties(t, way) })
	}
	panic(fmt.Sprintf("web: the API document cannot describe a %s", t))
}

func nullable(schema object) object {
	if name, ok := schema["type"].(string); ok {
		schema["type"] = []any{name, "null"}
		return schema
	}
	return object{"anyOf": []any{schema, object{"type": "null"}}}
}

func (d *document) component(t reflect.Type, name string, build func() object) object {
	name = strings.TrimPrefix(name, "api")
	name = strings.ToUpper(name[:1]) + name[1:]
	switch d.types[name] {
	case nil:
		d.types[name] = t
		d.schemas[name] = build()
	case t:
	default:
		panic(fmt.Sprintf("web: %s and %s are both called %s in the API document", d.types[name], t, name))
	}
	return object{"$ref": "#/components/schemas/" + name}
}

func (d *document) properties(t reflect.Type, way heading) object {
	props := object{}
	var needed []any
	for _, p := range propertiesOf(t) {
		schema := d.schema(p.typ, way)
		if p.doc != "" {
			schema["description"] = p.doc
		}
		props[p.name] = schema
		if way == leaving || p.typ.Kind() != reflect.Pointer {
			needed = append(needed, p.name)
		}
	}
	out := object{"type": "object", "properties": props}
	if needed != nil {
		out["required"] = needed
	}
	if way == arriving {
		out["additionalProperties"] = false
	}
	return out
}
