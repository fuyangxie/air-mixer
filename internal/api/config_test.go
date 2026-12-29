package api

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/yeixio/air-mixer/internal/db"
	"github.com/yeixio/air-mixer/internal/router"
	"github.com/yeixio/air-mixer/internal/service"
)

func TestConfigExportImportRoundTrip(t *testing.T) {
	a := newTestAPI(t, nil)
	ctx := context.Background()
	a.expect("POST", "/api/servers", `{"id":"s1","name":"Phone","protocol":"fake"}`, 201, nil)
	a.expect("POST", "/api/clients", `{"id":"c1","name":"Speaker","protocol":"fake","address":"10.0.0.5:7000"}`, 201, nil)
	a.expect("POST", "/api/routes", `{"id":"r1","name":"Party","source_name":"Phone","dest_names":["Speaker"],"volume":0.8,"enabled":true}`, 201, nil)
	if err := a.store.SetClientPairing(ctx, "c1", `{"pk":"secret"}`); err != nil {
		t.Fatal(err)
	}

	var cfg service.Config
	a.expect("GET", "/api/config/export", "", 200, &cfg)
	if cfg.Version != 1 || len(cfg.Servers) != 1 || len(cfg.Clients) != 1 || len(cfg.Routes) != 1 {
		t.Fatalf("exported %+v", cfg)
	}
	if cfg.Servers[0].ID != "s1" || cfg.Clients[0].ID != "c1" || cfg.Routes[0].ID != "r1" {
		t.Errorf("exported IDs: %+v", cfg)
	}
	if cfg.Clients[0].Pairing != "" || !cfg.Clients[0].Paired {
		t.Errorf("exported client = %+v; want paired true without the secret", cfg.Clients[0])
	}
	rec := a.do("GET", "/api/config/export", "", nil)
	if rec.Code != 200 {
		t.Fatalf("export = %d %s", rec.Code, rec.Body.String())
	}
	if body := rec.Body.String(); strings.Contains(body, "secret") || strings.Contains(body, `"pairing"`) {
		t.Errorf("export leaked pairing: %s", body)
	}
	raw, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}

	var counts map[string]int
	a.expect("POST", "/api/config/import?replace=true", `{"version":1,"servers":[],"clients":[],"routes":[]}`, 200, &counts)
	if counts["servers"] != 0 || counts["clients"] != 0 || counts["routes"] != 0 {
		t.Errorf("wipe counts = %v", counts)
	}
	var servers []db.Server
	a.expect("GET", "/api/servers", "", 200, &servers)
	if len(servers) != 0 {
		t.Errorf("servers after wipe = %+v", servers)
	}
	var routes []router.RouteStatus
	a.expect("GET", "/api/routes", "", 200, &routes)
	if len(routes) != 0 {
		t.Errorf("routes after wipe = %+v", routes)
	}

	a.expect("POST", "/api/config/import?replace=true", string(raw), 200, &counts)
	if counts["servers"] != 1 || counts["clients"] != 1 || counts["routes"] != 1 {
		t.Errorf("import counts = %v", counts)
	}
	got, err := a.store.GetClient(ctx, "c1")
	if err != nil {
		t.Fatal(err)
	}
	if got.Name != "Speaker" || got.Address != "10.0.0.5:7000" || got.Pairing != "" || got.Paired {
		t.Errorf("imported client = %+v; pairing cannot be restored from an export", got)
	}
	var st struct {
		Adapters []struct {
			ID string `json:"id"`
		} `json:"adapters"`
	}
	a.expect("GET", "/api/status", "", 200, &st)
	if len(st.Adapters) != 2 || st.Adapters[0].ID != "c1" || st.Adapters[1].ID != "s1" {
		t.Errorf("adapters after import = %+v", st.Adapters)
	}

	var cfg2 service.Config
	a.expect("GET", "/api/config/export", "", 200, &cfg2)
	strip := func(c service.Config) service.Config {
		for _, v := range c.Servers {
			v.CreatedAt, v.UpdatedAt = time.Time{}, time.Time{}
		}
		for _, v := range c.Clients {
			v.CreatedAt, v.UpdatedAt = time.Time{}, time.Time{}
			v.Paired = false
		}
		for _, v := range c.Routes {
			v.CreatedAt, v.UpdatedAt = time.Time{}, time.Time{}
		}
		return c
	}
	if !reflect.DeepEqual(strip(cfg2), strip(cfg)) {
		g, _ := json.MarshalIndent(strip(cfg2), "", "  ")
		w, _ := json.MarshalIndent(strip(cfg), "", "  ")
		t.Errorf("round-trip export differs:\n got %s\nwant %s", g, w)
	}
}

func TestConfigImportErrorsAndReplace(t *testing.T) {
	a := newTestAPI(t, nil)
	a.expect("POST", "/api/servers", `{"id":"s1","name":"Phone","protocol":"fake"}`, 201, nil)
	a.expect("POST", "/api/clients", `{"id":"c1","name":"Speaker","protocol":"fake"}`, 201, nil)
	a.expect("POST", "/api/routes", `{"id":"r1","name":"Party","source_name":"Phone","dest_names":["Speaker"]}`, 201, nil)

	type apiError struct {
		Error  string                      `json:"error"`
		Code   string                      `json:"code"`
		Errors []service.ConfigRecordError `json:"errors"`
	}
	var got apiError
	a.expect("POST", "/api/config/import", `{"version":2}`, 400, &got)
	if !strings.Contains(got.Error, "version") || len(got.Errors) != 0 {
		t.Errorf("version error = %+v", got)
	}

	bad := `{"version":1,"servers":[{"id":"s2","name":"","protocol":"fake"}],"clients":[],"routes":[{"id":"r2","name":"Bad","source_name":"Phone","dest_names":["Ghost"],"volume":1,"enabled":true}]}`
	a.expect("POST", "/api/config/import", bad, 400, &got)
	if !strings.HasPrefix(got.Error, "invalid config:") || len(got.Errors) != 2 {
		t.Fatalf("record errors = %+v", got)
	}
	if got.Errors[0].Kind != "server" || got.Errors[0].Index != 0 || got.Errors[0].ID != "s2" || got.Errors[0].Code != "name_required" {
		t.Errorf("server error = %+v", got.Errors[0])
	}
	if got.Errors[1].Kind != "route" || got.Errors[1].Index != 0 || got.Errors[1].ID != "r2" || !strings.Contains(got.Errors[1].Error, "Ghost") {
		t.Errorf("route error = %+v", got.Errors[1])
	}

	// A rejected import changes nothing, even with replace.
	var servers []db.Server
	a.expect("GET", "/api/servers", "", 200, &servers)
	if len(servers) != 1 || servers[0].ID != "s1" {
		t.Errorf("servers changed by rejected import: %+v", servers)
	}
	var routes []router.RouteStatus
	a.expect("GET", "/api/routes", "", 200, &routes)
	if len(routes) != 1 || routes[0].ID != "r1" {
		t.Errorf("routes changed by rejected import: %+v", routes)
	}

	// A server whose protocol the factory rejects is a per-record error too.
	a.expect("POST", "/api/config/import", `{"version":1,"servers":[{"id":"s9","name":"X","protocol":"nope"}]}`, 400, &got)
	if len(got.Errors) != 1 || got.Errors[0].Kind != "server" || !strings.Contains(got.Errors[0].Error, "unsupported") {
		t.Errorf("protocol error = %+v", got)
	}

	// Bad query and body errors.
	a.expect("POST", "/api/config/import?replace=maybe", `{"version":1}`, 400, &got)
	if got.Error != "replace must be true or false" {
		t.Errorf("bad replace error = %+v", got)
	}
	a.expect("POST", "/api/config/import", `{"version":`, 400, &got)
	if got.Code != "invalid_json" {
		t.Errorf("malformed body = %+v", got)
	}
	a.expect("POST", "/api/config/import", ``, 400, &got)
	if got.Code != "invalid_json" {
		t.Errorf("empty body = %+v", got)
	}

	// Without replace, records not in the document stay.
	var counts map[string]int
	a.expect("POST", "/api/config/import", `{"version":1,"servers":[{"id":"s2","name":"Radio","protocol":"fake","enabled":false}]}`, 200, &counts)
	if counts["servers"] != 1 {
		t.Errorf("upsert counts = %v", counts)
	}
	a.expect("GET", "/api/servers", "", 200, &servers)
	if len(servers) != 2 {
		t.Errorf("servers after partial import = %+v", servers)
	}

	// With replace, missing records go; a route left pointing at a removed
	// device rejects the whole import.
	a.expect("POST", "/api/config/import?replace=true", `{"version":1,"servers":[{"id":"s1","name":"Phone","protocol":"fake"}],"clients":[],"routes":[{"id":"rx","name":"Bad","source_name":"Ghost","dest_names":["Nobody"],"volume":1,"enabled":true}]}`, 400, &got)
	if len(got.Errors) != 2 {
		t.Errorf("dangling route errors = %+v", got.Errors)
	}
	a.expect("GET", "/api/servers", "", 200, &servers)
	if len(servers) != 2 {
		t.Errorf("servers changed by rejected replace: %+v", servers)
	}

	a.expect("POST", "/api/config/import?replace=true", `{"version":1,"servers":[{"id":"s1","name":"Living","protocol":"fake","enabled":false}],"clients":[],"routes":[]}`, 200, &counts)
	if counts["servers"] != 1 || counts["clients"] != 0 || counts["routes"] != 0 {
		t.Errorf("replace counts = %v", counts)
	}
	a.expect("GET", "/api/servers", "", 200, &servers)
	if len(servers) != 1 || servers[0].ID != "s1" || servers[0].Name != "Living" || servers[0].Enabled {
		t.Errorf("servers after replace = %+v", servers)
	}
	var clients []db.Client
	a.expect("GET", "/api/clients", "", 200, &clients)
	if len(clients) != 0 {
		t.Errorf("clients after replace = %+v", clients)
	}
	a.expect("GET", "/api/routes", "", 200, &routes)
	if len(routes) != 0 {
		t.Errorf("routes after replace = %+v", routes)
	}
}
