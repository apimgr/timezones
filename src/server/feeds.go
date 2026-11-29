package server

import (
	"encoding/xml"
	"net/http"
	"strings"
	"time"
)

func (s *Server) handleAtomFeed(w http.ResponseWriter, r *http.Request) {
	feedURL := s.buildURL(r, "/feed.xml")
	w.Header().Set("Content-Type", "application/atom+xml; charset=utf-8")
	w.Header().Set("Cache-Control", "public, max-age=300")
	_, _ = w.Write([]byte(xml.Header))
	_, _ = w.Write([]byte(`<feed xmlns="http://www.w3.org/2005/Atom"><title>Timezones API</title><id>` + xmlEscape(feedURL) + `</id><updated>` + time.Now().UTC().Format(time.RFC3339) + `</updated><link rel="self" href="` + xmlEscape(feedURL) + `"/><link href="` + xmlEscape(s.buildURL(r, "/")) + `"/><author><name>Timezones API</name></author></feed>`))
}

func (s *Server) handleRSSFeed(w http.ResponseWriter, r *http.Request) {
	feedURL := s.buildURL(r, "/rss.xml")
	w.Header().Set("Content-Type", "application/rss+xml; charset=utf-8")
	w.Header().Set("Cache-Control", "public, max-age=300")
	_, _ = w.Write([]byte(xml.Header))
	_, _ = w.Write([]byte(`<rss version="2.0"><channel><title>Timezones API</title><link>` + xmlEscape(s.buildURL(r, "/")) + `</link><description>Public timezone reference data updates</description><atom:link xmlns:atom="http://www.w3.org/2005/Atom" href="` + xmlEscape(feedURL) + `" rel="self" type="application/rss+xml"/></channel></rss>`))
}

func xmlEscape(value string) string {
	var escaped strings.Builder
	_ = xml.EscapeText(&escaped, []byte(value))
	return escaped.String()
}
