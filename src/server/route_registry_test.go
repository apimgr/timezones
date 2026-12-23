package server

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-chi/chi/v5"
)

func TestRouteRegistryMountsAndFindsVersionedWildcardRoutes(t *testing.T) {
	router := chi.NewRouter()
	registry := newRouteRegistry(router)
	registry.version = "v3"
	handler := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
	registry.Add(Route{Method: http.MethodGet, Path: "/api/{api_version}/timezones/utc/*", Handler: handler})

	for _, path := range []string{"/api/v3/timezones/utc/America/New_York", "/api/v3/timezones/utc/Etc/UTC"} {
		request := httptest.NewRequest(http.MethodGet, path, nil)
		response := httptest.NewRecorder()
		router.ServeHTTP(response, request)
		if response.Code != http.StatusNoContent {
			t.Errorf("GET %s status = %d, want %d", path, response.Code, http.StatusNoContent)
		}
		if _, ok := registry.Find(http.MethodGet, path); !ok {
			t.Errorf("route registry did not find %s", path)
		}
	}
	if _, ok := registry.Find(http.MethodGet, "/api/v2/timezones/utc/Etc/UTC"); ok {
		t.Fatal("route registry matched a different API version")
	}
	if _, ok := registry.Find(http.MethodPost, "/api/v3/timezones/utc/Etc/UTC"); ok {
		t.Fatal("route registry matched a different method")
	}
}

func TestRouteRegistryRejectsInvalidAndDuplicateRoutes(t *testing.T) {
	handler := http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})
	for _, route := range []Route{{Method: http.MethodGet, Path: "/missing-handler"}, {Path: "/missing-method", Handler: handler}, {Method: http.MethodGet, Handler: handler}} {
		registry := newRouteRegistry(chi.NewRouter())
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("Add(%+v) did not reject an incomplete route", route)
				}
			}()
			registry.Add(route)
		}()
	}
	registry := newRouteRegistry(chi.NewRouter())
	valid := Route{Method: http.MethodGet, Path: "/same", Handler: handler}
	registry.Add(valid)
	defer func() {
		if recover() == nil {
			t.Fatal("Add did not reject a duplicate method/path")
		}
	}()
	registry.Add(valid)
}

func TestRouteRegistryListedAndRouteMetadata(t *testing.T) {
	registry := newRouteRegistry(chi.NewRouter())
	handler := http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})
	for _, route := range []Route{
		{Method: http.MethodGet, Path: "/z", OperationID: "z", Listed: true, Handler: handler},
		{Method: http.MethodGet, Path: "/a", OperationID: "a", Listed: true, Handler: handler},
		{Method: http.MethodGet, Path: "/operator", Listed: true, Auth: "operator", Handler: handler},
		{Method: http.MethodGet, Path: "/service", Listed: true, Auth: "service", Handler: handler},
		{Method: http.MethodGet, Path: "/internal", Listed: true, Internal: true, Handler: handler},
	} {
		registry.Add(route)
	}
	listed := registry.Listed()
	if len(listed) != 2 || listed[0].Path != "/a" || listed[1].Path != "/z" {
		t.Fatalf("Listed() = %#v, want sorted public routes only", listed)
	}
	listed[0].Path = "/mutated"
	if registry.Routes()[1].Path != "/a" {
		t.Fatal("Routes() exposed the registry's backing slice")
	}
	if routeOperationID(http.MethodGet, "/server/help/mcp") != "getServerHelpMcp" {
		t.Fatal("routeOperationID did not create camelCase IDs")
	}
}

func TestDebugRoutesDeclareDebugOnlyMetadata(t *testing.T) {
	server := newTestServer(t)
	registry := newRouteRegistry(chi.NewRouter())
	server.mountDebugRoutes(registry)
	route, ok := registry.Find(http.MethodGet, "/debug/vars")
	if !ok || !route.DebugOnly || !route.Internal || route.Auth != "operator" {
		t.Fatalf("debug route metadata = %+v, found=%t", route, ok)
	}
	gallery, ok := registry.Find(http.MethodGet, "/debug/components")
	if !ok || !gallery.DebugOnly || !gallery.Internal || gallery.Auth != "operator" {
		t.Fatalf("component gallery route metadata = %+v, found=%t", gallery, ok)
	}
}

func TestRouteQueryMetadata(t *testing.T) {
	for _, path := range []string{
		"/api/{api_version}/timezones",
		"/api/{api_version}/timezones/search",
		"/api/{api_version}/timezones/offset/{offset}",
		"/api/{api_version}/server/preferences/sync/import",
		"/api/{api_version}/server/contact",
		"/api/{api_version}/server/graphql",
		"/api/graphql",
		"/api/{api_version}/count",
	} {
		if parameters := routeQueryMetadata(path); parameters == nil {
			t.Errorf("routeQueryMetadata(%q) returned a nil parameter list", path)
		}
	}
	if got := routeQueryMetadata("/api/{api_version}/timezones/search"); len(got) != 3 || got[0].Name != "q" {
		t.Fatalf("search query metadata = %#v", got)
	}
}
