package gofi

import (
	"fmt"
	"strings"

	"github.com/michaelolof/gofi/cont"
	"github.com/michaelolof/gofi/validators/rules"
)

type muxOptions struct {
	errHandler       func(err error, c Context)
	customValidators rules.ContextValidators
	customSpecs      CustomSpecs
	bodyParsers      []BodyParser
	schemaRules      SchemaRulesMap
	bodyLimit        int  // MaxRequestBodySize
	methodNotAllowed bool // respond 405 instead of 404 on method mismatch
	limits           RequestLimits
	// allowEncodedSeparators accepts %2F, %5C and %00 in request paths.
	allowEncodedSeparators bool
}

func defaultMuxOptions() *muxOptions {
	bp := make([]BodyParser, 0, 20)
	bp = append(bp, &JSONBodyParser{}, &FormBodyParser{}, &MultipartBodyParser{})

	return &muxOptions{
		errHandler:       defaultErrorHandler,
		customValidators: make(rules.ContextValidators),
		customSpecs:      make(CustomSpecs),
		bodyParsers:      bp,
		schemaRules:      make(SchemaRulesMap),
		bodyLimit:        4 * 1024 * 1024, // 4 MB default
		methodNotAllowed: true,            // enabled by default
		limits:           DefaultRequestLimits(),
	}
}

func (m *muxOptions) getSerializer(contentType cont.ContentType) (BodyParser, error) {
	for _, bp := range m.bodyParsers {
		if bp.Match(string(contentType)) {
			return bp, nil
		}
	}
	return nil, fmt.Errorf("body parser not defined for content type '%s'", contentType)
}

// type SerializerFn map[cont.ContentType]SchemaEncoder
type SerializerFn func(cont.ContentType) (BodyParser, bool)

type SchemaRulesMap map[string]map[string]*schemaRules

func (s SchemaRulesMap) SetRules(pattern, method string, rules *schemaRules) {
	if s == nil {
		return
	}

	if s[pattern] == nil {
		s[pattern] = map[string]*schemaRules{
			strings.ToLower(method): rules,
		}
	} else {
		s[pattern][strings.ToLower(method)] = rules
	}
}

func (s SchemaRulesMap) GetRules(pattern, method string) *schemaRules {
	if s != nil {
		if x, ok := s[pattern]; ok {
			if y, ok := x[strings.ToLower(method)]; ok {
				return y
			}
		}
	}
	return nil
}

type Validator interface {
	Name() string
	Rule(c ValidatorContext) func(val any) error
}
