package web

import (
	"errors"
	"maps"
	"net/http"

	"github.com/BartolottiLuca/plantation/internal/store"
)

// refusal is a request turned down for a reason its sender is told. The pages
// and the API give the same ones (SPEC §21).
type refusal struct {
	Code    refusalCode
	Message string
	Fields  fieldErrors
}

func (r *refusal) Error() string { return string(r.Code) + ": " + r.Message }

type refusalCode string

const (
	codeMalformed        refusalCode = "malformed"
	codeSignedOut        refusalCode = "signed_out"
	codeForbidden        refusalCode = "forbidden"
	codeCrossSite        refusalCode = "cross_site"
	codeNoHousehold      refusalCode = "no_household"
	codeNotFound         refusalCode = "not_found"
	codeConflict         refusalCode = "conflict"
	codeHouseholdChanged refusalCode = "household_changed"
	codeNotJSON          refusalCode = "not_json"
	codeInvalid          refusalCode = "invalid"
	codeRateLimited      refusalCode = "rate_limited"
	codeInternal         refusalCode = "internal"
	codeUnavailable      refusalCode = "unavailable"
)

var refusalStatus = map[refusalCode]int{
	codeMalformed:        http.StatusBadRequest,
	codeSignedOut:        http.StatusUnauthorized,
	codeForbidden:        http.StatusForbidden,
	codeCrossSite:        http.StatusForbidden,
	codeNoHousehold:      http.StatusForbidden,
	codeNotFound:         http.StatusNotFound,
	codeConflict:         http.StatusConflict,
	codeHouseholdChanged: http.StatusConflict,
	codeNotJSON:          http.StatusUnsupportedMediaType,
	codeInvalid:          http.StatusUnprocessableEntity,
	codeRateLimited:      http.StatusTooManyRequests,
	codeInternal:         http.StatusInternalServerError,
	codeUnavailable:      http.StatusServiceUnavailable,
}

// pageStatus differs from the API's in one place: a form that was refused has
// always been a 400.
func (r *refusal) pageStatus() int {
	if r.Code == codeInvalid {
		return http.StatusBadRequest
	}
	return refusalStatus[r.Code]
}

// asRefusal returns nil for an error that is ours to log and not theirs to read.
func asRefusal(err error) *refusal {
	var no *refusal
	switch {
	case errors.As(err, &no):
		return no
	case errors.Is(err, store.ErrNotFound):
		return notThere
	}
	return nil
}

// fieldErrors says what is wrong with each value, by the name its input has on
// the page and in the API.
type fieldErrors map[string]string

// set keeps the first thing said about a field.
func (e fieldErrors) set(field, msg string) {
	if _, taken := e[field]; !taken {
		e[field] = msg
	}
}

func (e fieldErrors) merge(more fieldErrors) {
	for field, msg := range maps.All(more) {
		e.set(field, msg)
	}
}

// refusal is nil when there is nothing wrong.
func (e fieldErrors) refusal() error {
	if len(e) == 0 {
		return nil
	}
	return &refusal{Code: codeInvalid, Message: "Some values were not accepted.", Fields: e}
}
