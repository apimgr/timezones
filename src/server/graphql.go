package server

import (
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"net/http"
	"strings"
	"time"

	"github.com/apimgr/timezones/src/common/i18n"
	"github.com/apimgr/timezones/src/timezones"
	graphql "github.com/graph-gophers/graphql-go"
)

func timezoneGraphQLSchema(lang string) string {
	t := func(key string) string {
		return fmt.Sprintf("\"\"\"%s\"\"\"", i18n.Translate(lang, "graphql_schema."+key))
	}
	return fmt.Sprintf(`
%s
type Timezone {
  %s value: String!
  %s abbr: String!
  %s offset: Float!
  %s isdst: Boolean!
  %s text: String!
  %s utc: [String!]!
}

%s
type CurrentTime {
  %s timezone: String!
  %s currentTime: String!
  %s utcOffset: String!
}

%s
type Stats {
  %s totalTimezones: Int!
  %s totalUTCEntries: Int!
  %s dstTimezones: Int!
  %s nonDSTTimezones: Int!
}

%s
type Query {
  %s timezones(offset: Float, isdst: Boolean): [Timezone!]!
  %s search(query: String!): [Timezone!]!
  %s timezone(identifier: String!): Timezone
  %s currentTime(identifier: String!): CurrentTime
  %s stats: Stats!
}
`,
		t("type_timezone"), t("field_name"), t("field_abbr"), t("field_offset"), t("field_dst"), t("field_label"), t("field_identifiers"),
		t("type_current_time"), t("field_lookup"), t("field_current"), t("field_offset"),
		t("type_stats"), t("field_total"), t("field_total"), t("field_dst"), t("field_dst"),
		t("type_query"), t("field_list"), t("field_search"), t("field_lookup"), t("field_current"), t("field_stats"))
}

type graphQLRequest struct {
	Query         string                 `json:"query"`
	OperationName string                 `json:"operationName"`
	Variables     map[string]interface{} `json:"variables"`
}

type graphQLRoot struct {
	server   *Server
	language string
}

type graphQLTimezone struct{ timezone timezones.Timezone }

func (t *graphQLTimezone) Value() string   { return t.timezone.Value }
func (t *graphQLTimezone) Abbr() string    { return t.timezone.Abbr }
func (t *graphQLTimezone) Offset() float64 { return t.timezone.Offset }
func (t *graphQLTimezone) Isdst() bool     { return t.timezone.IsDST }
func (t *graphQLTimezone) Text() string    { return t.timezone.Text }
func (t *graphQLTimezone) Utc() []string   { return t.timezone.UTC }

type graphQLCurrentTime struct {
	timezone    string
	currentTime string
	utcOffset   string
}

func (c *graphQLCurrentTime) Timezone() string    { return c.timezone }
func (c *graphQLCurrentTime) CurrentTime() string { return c.currentTime }
func (c *graphQLCurrentTime) UtcOffset() string   { return c.utcOffset }

type graphQLStats struct {
	totalTimezones  int32
	totalUTCEntries int32
	dstTimezones    int32
	nonDSTTimezones int32
}

func (s *graphQLStats) TotalTimezones() int32  { return s.totalTimezones }
func (s *graphQLStats) TotalUTCEntries() int32 { return s.totalUTCEntries }
func (s *graphQLStats) DstTimezones() int32    { return s.dstTimezones }
func (s *graphQLStats) NonDstTimezones() int32 { return s.nonDSTTimezones }

func (r *graphQLRoot) Timezones(args struct {
	Offset *float64
	Isdst  *bool
}) []*graphQLTimezone {
	records := r.server.tzService.GetAll()
	result := make([]*graphQLTimezone, 0, len(records))
	for _, record := range records {
		if args.Offset != nil && record.Offset != *args.Offset {
			continue
		}
		if args.Isdst != nil && record.IsDST != *args.Isdst {
			continue
		}
		result = append(result, &graphQLTimezone{timezone: record})
	}
	return result
}

func (r *graphQLRoot) Search(args struct{ Query string }) []*graphQLTimezone {
	records := r.server.tzService.Search(args.Query)
	result := make([]*graphQLTimezone, 0, len(records))
	for _, record := range records {
		result = append(result, &graphQLTimezone{timezone: record})
	}
	return result
}

func (r *graphQLRoot) Timezone(args struct{ Identifier string }) *graphQLTimezone {
	record := r.server.tzService.GetByUTC(args.Identifier)
	if record == nil {
		record = r.server.tzService.GetByValue(args.Identifier)
	}
	if record == nil {
		return nil
	}
	return &graphQLTimezone{timezone: *record}
}

func (r *graphQLRoot) CurrentTime(args struct{ Identifier string }) (*graphQLCurrentTime, error) {
	if len(args.Identifier) == 0 || len(args.Identifier) > 128 {
		return nil, fmt.Errorf("%s", i18n.Translate(r.language, "errors.invalid_timezone"))
	}
	location, err := time.LoadLocation(args.Identifier)
	if err != nil {
		return nil, fmt.Errorf("%s", i18n.Translate(r.language, "errors.unknown_timezone"))
	}
	current := time.Now().In(location)
	_, offset := current.Zone()
	minutes := offset / 60
	sign := "+"
	if minutes < 0 {
		sign = "-"
		minutes = -minutes
	}
	return &graphQLCurrentTime{
		timezone:    args.Identifier,
		currentTime: current.Format(time.RFC3339),
		utcOffset:   fmt.Sprintf("%s%02d:%02d", sign, minutes/60, minutes%60),
	}, nil
}

func (r *graphQLRoot) Stats() *graphQLStats {
	stats := r.server.tzService.GetStats()
	return &graphQLStats{
		totalTimezones:  int32(stats["total_timezones"].(int)),
		totalUTCEntries: int32(stats["total_utc_entries"].(int)),
		dstTimezones:    int32(stats["dst_timezones"].(int)),
		nonDSTTimezones: int32(stats["non_dst_timezones"].(int)),
	}
}

func (s *Server) graphQL(lang string) (*graphql.Schema, error) {
	if cached, ok := s.graphqlSchemas.Load(lang); ok {
		result := cached.(graphQLSchemaResult)
		return result.schema, result.err
	}
	schema, err := graphql.ParseSchema(
		timezoneGraphQLSchema(lang),
		&graphQLRoot{server: s, language: lang},
		graphql.MaxDepth(4),
		graphql.MaxQueryLength(8192),
		graphql.MaxParallelism(4),
		graphql.UseStringDescriptions(),
	)
	result := graphQLSchemaResult{schema: schema, err: err}
	actual, _ := s.graphqlSchemas.LoadOrStore(lang, result)
	result = actual.(graphQLSchemaResult)
	return result.schema, result.err
}

type graphQLSchemaResult struct {
	schema *graphql.Schema
	err    error
}

func (s *Server) handleGraphQL(w http.ResponseWriter, r *http.Request) {
	lang := requestLanguage(r)
	translate := func(key string) string { return i18n.Translate(lang, key) }
	var request graphQLRequest
	switch r.Method {
	case http.MethodGet:
		if len(r.URL.RawQuery) > 65536 {
			respondError(w, http.StatusBadRequest, translate("errors.api_payload_too_large"))
			return
		}
		request.Query = r.URL.Query().Get("query")
		request.OperationName = r.URL.Query().Get("operationName")
		if rawVariables := r.URL.Query().Get("variables"); rawVariables != "" {
			decoder := json.NewDecoder(strings.NewReader(rawVariables))
			if err := decoder.Decode(&request.Variables); err != nil || request.Variables == nil {
				respondError(w, http.StatusBadRequest, translate("errors.api_bad_request"))
				return
			}
			if err := decoder.Decode(new(interface{})); err != io.EOF {
				respondError(w, http.StatusBadRequest, translate("errors.api_bad_request"))
				return
			}
		}
		if request.Query == "" {
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, translate("graphql.query_usage")+"\n")
			return
		}
	case http.MethodPost:
		mediaType, _, mediaErr := mime.ParseMediaType(r.Header.Get("Content-Type"))
		if mediaErr != nil || mediaType != "application/json" {
			respondError(w, http.StatusUnsupportedMediaType, translate("errors.api_unsupported_media_type"))
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 65536)
		decoder := json.NewDecoder(r.Body)
		if err := decoder.Decode(&request); err != nil {
			respondError(w, http.StatusBadRequest, translate("errors.api_bad_request"))
			return
		}
		if err := decoder.Decode(new(interface{})); err != io.EOF {
			respondError(w, http.StatusBadRequest, translate("errors.api_bad_request"))
			return
		}
	default:
		w.Header().Set("Allow", "GET, POST")
		respondError(w, http.StatusMethodNotAllowed, translate("errors.api_method_not_allowed"))
		return
	}
	if request.Query == "" {
		respondError(w, http.StatusBadRequest, translate("errors.api_bad_request"))
		return
	}
	schema, err := s.graphQL(lang)
	if err != nil {
		respondError(w, http.StatusInternalServerError, translate("errors.api_unavailable"))
		return
	}
	response := schema.Exec(r.Context(), request.Query, request.OperationName, request.Variables)
	for _, executionError := range response.Errors {
		if len(executionError.Path) == 0 {
			executionError.Message = translate("errors.api_bad_request")
		}
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	if err := json.NewEncoder(w).Encode(response); err != nil {
		return
	}
}
