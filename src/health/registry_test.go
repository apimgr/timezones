package health

import "testing"

func TestRegistryCachesResultsInRegistrationOrder(t *testing.T) {
	registry := NewRegistry()
	firstCalls, secondCalls := 0, 0
	if err := registry.Register("geoip_country", false, func() string {
		firstCalls++
		return "degraded"
	}); err != nil {
		t.Fatal(err)
	}
	if err := registry.Register("blocklist_ads", true, func() string {
		secondCalls++
		return "ok"
	}); err != nil {
		t.Fatal(err)
	}
	if got := registry.Snapshot(); len(got) != 0 {
		t.Fatalf("Snapshot before refresh = %#v, want empty", got)
	}
	registry.Refresh()
	registry.Refresh()
	got := registry.Snapshot()
	if len(got) != 2 || got[0].Key != "geoip_country" || got[1].Key != "blocklist_ads" {
		t.Fatalf("snapshot order = %#v", got)
	}
	if got[0].Result.Status != "degraded" || got[1].Result.Status != "ok" || !got[1].Result.Critical {
		t.Fatalf("snapshot results = %#v", got)
	}
	if firstCalls != 2 || secondCalls != 2 {
		t.Fatalf("callback counts = %d, %d; want two refreshes", firstCalls, secondCalls)
	}
}

func TestRegistryRejectsInvalidChecksAndNormalizesStatus(t *testing.T) {
	registry := NewRegistry()
	if err := registry.Register("Bad-Key", false, func() string { return "ok" }); err == nil {
		t.Fatal("Register() accepted an unstable key")
	}
	if err := registry.Register("data_records", false, func() string { return "secret details" }); err != nil {
		t.Fatal(err)
	}
	registry.Refresh()
	if got := registry.Snapshot()[0].Result.Status; got != "error" {
		t.Fatalf("unrecognized callback status = %q, want error", got)
	}
}
