package web

import (
	"bytes"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"reflect"
	"strconv"
	"strings"
	"time"

	"github.com/BartolottiLuca/plantation/internal/domain"
	"github.com/google/uuid"
)

const (
	apiPrefix = "/api/v1"
	// householdHeader is how a client that may have been left open says which
	// household it means.
	householdHeader = "Sillgrove-Household"
)

// apiRoute is one operation of the API. The table of them is what gets mounted
// and what the OpenAPI document is written from.
type apiRoute struct {
	Name    string // the document's operationId
	Pattern string // as for http.ServeMux, below apiPrefix
	Summary string
	Who     audience
	// Accounts marks a route that is there only while sign-in is on.
	Accounts bool
	// Status is what a success answers. Zero means 200, or 204 with nothing to say.
	Status int
	// OrStatus is another success, which the operation chooses.
	OrStatus int
	Query    []apiQuery
	Do       operation
}

type apiQuery struct {
	Name, Doc    string
	Min, Max, Or int
}

// audience is who a route answers.
type audience int

const (
	// forHousehold is whoever acts for a household.
	forHousehold audience = iota
	// forPerson is that, and somebody signed in who has none.
	forPerson
	// forAnyone asks nothing.
	forAnyone
	// forScript is whoever holds a household token.
	forScript
)

func (r apiRoute) method() string {
	method, _, _ := strings.Cut(r.Pattern, " ")
	return method
}

func (r apiRoute) path() string {
	_, path, _ := strings.Cut(r.Pattern, " ")
	return path
}

func (r apiRoute) writes() bool { return r.method() != http.MethodGet }

func (r apiRoute) status() int {
	switch {
	case r.Status != 0:
		return r.Status
	case r.Do.out == nothingType:
		return http.StatusNoContent
	}
	return http.StatusOK
}

// apiCall is one request to an operation.
type apiCall struct {
	*http.Request
	Actor
	route apiRoute
	// w is for cookies; the frame writes the answer.
	w      http.ResponseWriter
	status int
}

// uuid reads a part of the path. What is not a UUID names nothing.
func (c *apiCall) uuid(name string) (uuid.UUID, error) {
	id, err := uuid.Parse(c.PathValue(name))
	if err != nil {
		return uuid.Nil, notThere
	}
	return id, nil
}

func (c *apiCall) query(name string) (int, error) {
	for _, q := range c.route.Query {
		if q.Name != name {
			continue
		}
		raw := c.URL.Query().Get(name)
		if raw == "" {
			return q.Or, nil
		}
		n, err := strconv.Atoi(raw)
		if err != nil || n < q.Min || n > q.Max {
			return 0, invalid(name, fmt.Sprintf("Must be a whole number from %d to %d", q.Min, q.Max))
		}
		return n, nil
	}
	panic("web: " + c.route.Name + " declares no query parameter " + name)
}

var notThere = &refusal{Code: codeNotFound, Message: "There is no such thing here."}

// invalid refuses one value.
func invalid(field, msg string) error { return fieldErrors{field: msg}.refusal() }

// nothing is a body that is not there.
type nothing struct{}

var nothingType = reflect.TypeFor[nothing]()

// operation is a function from a Go type to a Go type, seen from outside.
type operation struct {
	in, out reflect.Type
	run     func(*Server, *apiCall, []byte) (any, error)
}

func do[In, Out any](f func(*Server, *apiCall, In) (Out, error)) operation {
	op := operation{in: reflect.TypeFor[In](), out: reflect.TypeFor[Out]()}
	op.run = func(s *Server, c *apiCall, body []byte) (any, error) {
		var in In
		if op.in != nothingType {
			if err := readBody(body, &in); err != nil {
				return nil, err
			}
		}
		return f(s, c, in)
	}
	return op
}

func (s *Server) registerAPI(mux Mux) {
	for _, route := range apiRoutes() {
		if route.Accounts && s.Identity == nil {
			continue
		}
		mux.HandleFunc(route.method()+" "+apiPrefix+route.path(), s.api(route))
	}
	mux.HandleFunc(apiPrefix+"/", s.guarded(refuseJSON, func(w http.ResponseWriter, _ *http.Request) {
		refuseJSON(w, &refusal{Code: codeNotFound, Message: "There is no such route."})
	}))
}

func (s *Server) api(route apiRoute) http.HandlerFunc {
	return s.guarded(refuseJSON, func(w http.ResponseWriter, r *http.Request) {
		c := &apiCall{Request: r, route: route, w: w, status: route.status()}
		out, err := s.answer(c)
		if err == nil {
			err = writeJSON(w, c.status, out)
		}
		if err == nil {
			return
		}
		no := asRefusal(err)
		if no == nil {
			who := []any{"route", route.Pattern, "err", err}
			if c.hasHousehold() {
				who = append(who, "household_id", c.Household.ID.String())
			}
			if c.User != nil {
				who = append(who, "user_id", c.User.ID.String())
			}
			slog.Error("answering an api request", who...)
			no = &refusal{Code: codeInternal, Message: "Something went wrong here. It has been logged."}
		}
		refuseJSON(w, no)
	})
}

func (s *Server) answer(c *apiCall) (any, error) {
	if err := s.identify(c); err != nil {
		return nil, err
	}
	// Whatever carries a body says it is JSON, which no form on another site can.
	takes := c.route.Do.in != nothingType
	if takes || (c.route.writes() && c.ContentLength != 0) {
		if kind, _, err := mime.ParseMediaType(c.Header.Get("Content-Type")); err != nil || kind != "application/json" {
			return nil, &refusal{Code: codeNotJSON, Message: "Send the body as application/json."}
		}
	}
	var body []byte
	if takes {
		var err error
		if body, err = io.ReadAll(c.Body); err != nil {
			var large *http.MaxBytesError
			if errors.As(err, &large) {
				return nil, &refusal{Code: codeMalformed, Message: fmt.Sprintf("The body is over %d bytes.", large.Limit)}
			}
			return nil, &refusal{Code: codeMalformed, Message: "The body did not arrive whole."}
		}
	}
	return c.route.Do.run(s, c, body)
}

// identify settles who is asking, and whether they may ask this at all.
func (s *Server) identify(c *apiCall) error {
	switch c.route.Who {
	case forAnyone:
		return nil
	case forScript:
		return s.identifyScript(c)
	}
	a, err := s.Actor(c.Request)
	homeless := errors.Is(err, ErrNoHousehold)
	switch {
	case errors.Is(err, ErrSignedOut):
		return &refusal{Code: codeSignedOut, Message: "Sign in first."}
	case err != nil && !homeless:
		// Not wrapped: a household that has gone missing is not a 404 about their request.
		return errors.New("resolving who a request acts as: " + err.Error())
	}
	c.Actor = a
	if homeless && c.route.Who == forHousehold {
		return &refusal{Code: codeNoHousehold, Message: "You are in no household yet."}
	}
	if !c.route.writes() {
		return nil
	}
	if s.WriteToken != "" && c.Header.Get("Authorization") != "Bearer "+s.WriteToken {
		return &refusal{Code: codeSignedOut, Message: "Changes need the write token."}
	}
	if meant := c.Header.Get(householdHeader); meant != "" && meant != a.Household.ID.String() {
		return &refusal{Code: codeHouseholdChanged, Message: "You have switched household since, so nothing was changed."}
	}
	return nil
}

func refuseJSON(w http.ResponseWriter, no *refusal) {
	body := apiError{Error: apiErrorBody{Code: no.Code, Message: no.Message, Fields: no.Fields}}
	if err := writeJSON(w, refusalStatus[no.Code], body); err != nil {
		slog.Error("writing an api error", "err", err)
		w.WriteHeader(http.StatusInternalServerError)
	}
}

type apiError struct {
	Error apiErrorBody `json:"error"`
}

type apiErrorBody struct {
	Code    refusalCode `json:"code"`
	Message string      `json:"message" doc:"For a person to read."`
	Fields  fieldErrors `json:"fields" doc:"What is wrong with each value, by the name of its property. Empty unless code is invalid or conflict."`
}

var inUTC = json.WithMarshalers(json.MarshalToFunc(func(enc *jsontext.Encoder, t time.Time) error {
	return enc.WriteToken(jsontext.String(t.UTC().Format(time.RFC3339Nano)))
}))

// writeJSON writes nothing when it fails.
func writeJSON(w http.ResponseWriter, status int, body any) error {
	w.Header().Set("Cache-Control", "no-store")
	if _, none := body.(nothing); none {
		w.WriteHeader(status)
		return nil
	}
	var buf bytes.Buffer
	if err := json.MarshalWrite(&buf, body, inUTC, json.Deterministic(true)); err != nil {
		return fmt.Errorf("writing json: %w", err)
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(status)
	if _, err := w.Write(buf.Bytes()); err != nil {
		slog.Debug("sending json", "err", err)
	}
	return nil
}

// readBody is strict: a property we do not know is a mistake the client should
// hear about, not a value to lose.
func readBody(body []byte, in any) error {
	if err := json.Unmarshal(body, in, json.RejectUnknownMembers(true)); err != nil {
		return &refusal{Code: codeMalformed, Message: malformed(err)}
	}
	// Decoding leaves a zero for a property that is missing or null.
	errs := fieldErrors{}
	findUnusable(reflect.TypeOf(in).Elem(), body, "", errs)
	if _, whole := errs[""]; whole {
		return &refusal{Code: codeMalformed, Message: "The body must be an object."}
	}
	return errs.refusal()
}

func malformed(err error) string {
	var wrong *json.SemanticError
	if !errors.As(err, &wrong) {
		return "The body is not valid JSON."
	}
	at := string(wrong.JSONPointer)
	switch {
	case errors.Is(err, json.ErrUnknownName):
		return "There is no property " + at + " here."
	case at == "":
		return "The body is not the kind of value this takes."
	}
	return "The value at " + at + " is not of the type it should be."
}

const required = "Required"

// findUnusable looks for what the type says must be there and is not, and for
// text that Postgres cannot hold. A pointer may be null or left out; nothing else may.
func findUnusable(t reflect.Type, raw jsontext.Value, at string, errs fieldErrors) {
	null := len(raw) == 0 || raw.Kind() == 'n'
	if t.Kind() == reflect.Pointer {
		if !null {
			findUnusable(t.Elem(), raw, at, errs)
		}
		return
	}
	if null {
		errs.set(at, required)
		return
	}
	switch {
	case t.Kind() == reflect.String:
		var text string
		if json.Unmarshal(raw, &text) == nil && strings.ContainsRune(text, 0) {
			errs.set(at, "Cannot contain a NUL character")
		}
	case t.Kind() == reflect.Slice:
		var items []jsontext.Value
		if json.Unmarshal(raw, &items) == nil {
			for i, item := range items {
				findUnusable(t.Elem(), item, fmt.Sprintf("%s[%d]", at, i), errs)
			}
		}
	case t.Kind() == reflect.Struct && !isScalar(t):
		var members map[string]jsontext.Value
		if json.Unmarshal(raw, &members) == nil {
			for _, p := range propertiesOf(t) {
				name := p.name
				if at != "" {
					name = at + "." + name
				}
				findUnusable(p.typ, members[p.name], name, errs)
			}
		}
	}
}

// isScalar is a struct that JSON sees as one value.
func isScalar(t reflect.Type) bool {
	return t == reflect.TypeFor[time.Time]() || t == reflect.TypeFor[domain.Date]()
}

type property struct {
	name, doc string
	typ       reflect.Type
}

// propertiesOf is t's properties, those of the structs it embeds among them.
func propertiesOf(t reflect.Type) []property {
	var out []property
	for f := range t.Fields() {
		if f.Anonymous {
			out = append(out, propertiesOf(f.Type)...)
			continue
		}
		name := f.Tag.Get("json")
		if name == "" || strings.Contains(name, ",") {
			panic(fmt.Sprintf("web: %s.%s needs a json name and no options", t, f.Name))
		}
		out = append(out, property{name: name, doc: f.Tag.Get("doc"), typ: f.Type})
	}
	return out
}
