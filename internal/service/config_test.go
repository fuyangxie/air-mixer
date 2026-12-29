package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/yeixio/air-mixer/internal/db"
	"github.com/yeixio/air-mixer/internal/protocols"
	"github.com/yeixio/air-mixer/internal/router"
)

func mustConfig(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func sortedConfig(cfg *Config) *Config {
	out := &Config{Version: cfg.Version}
	for _, v := range cfg.Servers {
		c := *v
		c.CreatedAt, c.UpdatedAt = time.Time{}, time.Time{}
		out.Servers = append(out.Servers, &c)
	}
	for _, v := range cfg.Clients {
		c := *v
		c.CreatedAt, c.UpdatedAt = time.Time{}, time.Time{}
		if c.SleepAt != nil {
			at := c.SleepAt.UTC().Truncate(time.Millisecond)
			c.SleepAt = &at
		}
		out.Clients = append(out.Clients, &c)
	}
	for _, v := range cfg.Routes {
		c := *v
		c.CreatedAt, c.UpdatedAt = time.Time{}, time.Time{}
		c.DestNames = append([]string(nil), c.DestNames...)
		out.Routes = append(out.Routes, &c)
	}
	slices.SortFunc(out.Servers, func(a, b *db.Server) int { return strings.Compare(a.ID, b.ID) })
	slices.SortFunc(out.Clients, func(a, b *db.Client) int { return strings.Compare(a.ID, b.ID) })
	slices.SortFunc(out.Routes, func(a, b *db.Route) int { return strings.Compare(a.ID, b.ID) })
	return out
}

func adapterIDs(e *env) []string {
	st := e.svc.Status()
	out := make([]string, 0, len(st.Adapters))
	for _, a := range st.Adapters {
		out = append(out, a.ID)
	}
	return out
}

func TestConfigExportEmpty(t *testing.T) {
	e := newEnv(t, "")
	cfg, err := e.svc.ExportConfig(context.Background())
	mustConfig(t, err)
	raw, err := json.Marshal(cfg)
	mustConfig(t, err)
	if got, want := string(raw), `{"version":1,"servers":[],"clients":[],"routes":[]}`; got != want {
		t.Errorf("empty export = %s, want %s", got, want)
	}
}

func TestConfigExportImportRoundTrip(t *testing.T) {
	e := newEnv(t, "")
	ctx := context.Background()

	mustConfig(t, e.svc.CreateServer(ctx, &db.Server{ID: "s1", Name: "Phone", Protocol: "fake", Enabled: true}))
	mustConfig(t, e.svc.CreateServer(ctx, &db.Server{ID: "s2", Name: "Radio", Protocol: "fake"}))
	mustConfig(t, e.svc.CreateClient(ctx, &db.Client{ID: "c1", Name: "Speaker", Protocol: "fake", Address: "10.0.0.5:7000", Enabled: true}))
	mustConfig(t, e.svc.CreateClient(ctx, &db.Client{ID: "c2", Name: "Den", Protocol: "fake"}))
	mustConfig(t, e.svc.SetClientVolume(ctx, "c1", 0.4))
	sleepAt := time.Date(2027, 6, 1, 12, 0, 0, 123000000, time.UTC)
	mustConfig(t, e.db.SetClientSleep(ctx, "c1", &sleepAt))
	_, err := e.svc.CreateRoute(ctx, router.Route{
		ID: "r1", Name: "Party", SourceName: "Phone", DestNames: []string{"Speaker", "Den"},
		MixMode: router.MixModeAdd, Volume: 0.8, Enabled: true, Priority: 2,
	})
	mustConfig(t, err)
	_, err = e.svc.CreateRoute(ctx, router.Route{
		ID: "r2", Name: "Idle", SourceName: "Radio", DestNames: []string{"Den"}, Volume: 1,
	})
	mustConfig(t, err)

	cfg1, err := e.svc.ExportConfig(ctx)
	mustConfig(t, err)
	if cfg1.Version != ConfigVersion || len(cfg1.Servers) != 2 || len(cfg1.Clients) != 2 || len(cfg1.Routes) != 2 {
		t.Fatalf("exported %+v", cfg1)
	}
	if ids := adapterIDs(e); !reflect.DeepEqual(ids, []string{"c1", "s1"}) {
		t.Fatalf("before wipe adapters = %v", ids)
	}

	// Wipe everything with an empty replace import.
	empty := &Config{Version: ConfigVersion, Servers: []*db.Server{}, Clients: []*db.Client{}, Routes: []*db.Route{}}
	mustConfig(t, e.svc.ImportConfig(ctx, empty, true))
	if servers, err := e.svc.Servers(ctx); err != nil || len(servers) != 0 {
		t.Errorf("servers after wipe = %v, %v", servers, err)
	}
	if clients, err := e.svc.Clients(ctx); err != nil || len(clients) != 0 {
		t.Errorf("clients after wipe = %v, %v", clients, err)
	}
	if len(e.svc.Routes()) != 0 {
		t.Errorf("routes after wipe = %+v", e.svc.Routes())
	}
	if ids := adapterIDs(e); len(ids) != 0 {
		t.Errorf("adapters after wipe = %v", ids)
	}

	mustConfig(t, e.svc.ImportConfig(ctx, cfg1, true))
	if ids := adapterIDs(e); !reflect.DeepEqual(ids, []string{"c1", "s1"}) {
		t.Errorf("adapters after import = %v", ids)
	}
	r1, err := e.svc.Route("r1")
	mustConfig(t, err)
	if r1.Name != "Party" || r1.SourceName != "Phone" || !reflect.DeepEqual(r1.DestNames, []string{"Speaker", "Den"}) ||
		r1.MixMode != router.MixModeAdd || r1.Volume != 0.8 || r1.Priority != 2 || !r1.Enabled {
		t.Errorf("route after import = %+v", r1.Route)
	}
	if len(e.svc.Routes()) != 2 {
		t.Errorf("routes after import = %+v", e.svc.Routes())
	}

	cfg2, err := e.svc.ExportConfig(ctx)
	mustConfig(t, err)
	if got, want := sortedConfig(cfg2), sortedConfig(cfg1); !reflect.DeepEqual(got, want) {
		g, _ := json.MarshalIndent(got, "", "  ")
		w, _ := json.MarshalIndent(want, "", "  ")
		t.Errorf("round-trip config differs:\n got %s\nwant %s", g, w)
	}
	e.svc.scheduleSleep("c1", nil)
}

type recordingFactory struct {
	Factory
	mu      sync.Mutex
	pairing map[string]string
}

func (f *recordingFactory) Client(v *db.Client) (protocols.Client, error) {
	f.mu.Lock()
	if f.pairing == nil {
		f.pairing = map[string]string{}
	}
	f.pairing[v.ID] = v.Pairing
	f.mu.Unlock()
	return f.Factory.Client(v)
}

func (f *recordingFactory) clientPairing(id string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.pairing[id]
}

func TestConfigExportOmitsPairingAndImportKeepsStoredKeys(t *testing.T) {
	e := newEnv(t, "")
	ctx := context.Background()
	mustConfig(t, e.svc.CreateServer(ctx, &db.Server{ID: "s1", Name: "Phone", Protocol: "fake", Enabled: true}))
	mustConfig(t, e.svc.CreateClient(ctx, &db.Client{ID: "c1", Name: "Speaker", Protocol: "fake", Address: "10.0.0.5:7000", Enabled: true}))
	const secret = `{"pk":"secret-key"}`
	mustConfig(t, e.db.SetClientPairing(ctx, "c1", secret))
	old, err := e.svc.Client(ctx, "c1")
	mustConfig(t, err)

	cfg, err := e.svc.ExportConfig(ctx)
	mustConfig(t, err)
	if len(cfg.Clients) != 1 {
		t.Fatalf("exported clients = %+v", cfg.Clients)
	}
	if cfg.Clients[0].Pairing != "" || !cfg.Clients[0].Paired {
		t.Errorf("exported client = %+v; want no pairing and paired true", cfg.Clients[0])
	}
	raw, err := json.Marshal(cfg)
	mustConfig(t, err)
	if strings.Contains(string(raw), "secret-key") || strings.Contains(string(raw), `"pairing"`) {
		t.Errorf("export leaked pairing: %s", raw)
	}

	rf := &recordingFactory{Factory: e.svc.factory}
	e.svc.factory = rf
	updated := &db.Client{ID: "c1", Name: "Speaker 2", Protocol: "fake", Address: "10.0.0.6:7000", Enabled: true, Volume: 0.25}
	mustConfig(t, e.svc.ImportConfig(ctx, &Config{
		Version: ConfigVersion,
		Servers: cfg.Servers,
		Clients: []*db.Client{updated},
		Routes:  []*db.Route{},
	}, false))

	got, err := e.svc.Client(ctx, "c1")
	mustConfig(t, err)
	if got.Name != "Speaker 2" || got.Address != "10.0.0.6:7000" || got.Volume != 0.25 {
		t.Errorf("updated client = %+v", got)
	}
	if got.Pairing != secret || !got.Paired {
		t.Errorf("pairing keys were not kept: %+v", got)
	}
	if !got.CreatedAt.Equal(old.CreatedAt) {
		t.Errorf("created_at changed: %v -> %v", old.CreatedAt, got.CreatedAt)
	}
	if p := rf.clientPairing("c1"); p != secret {
		t.Errorf("restarted runtime client got pairing %q, want the stored keys", p)
	}
}

func TestConfigImportUpsertAndReplace(t *testing.T) {
	e := newEnv(t, "")
	ctx := context.Background()
	mustConfig(t, e.svc.CreateServer(ctx, &db.Server{ID: "s1", Name: "Phone", Protocol: "fake", Enabled: true}))
	mustConfig(t, e.svc.CreateClient(ctx, &db.Client{ID: "c1", Name: "Speaker", Protocol: "fake", Address: "10.0.0.5:7000", Enabled: true}))
	_, err := e.svc.CreateRoute(ctx, router.Route{ID: "r1", Name: "Party", SourceName: "Phone", DestNames: []string{"Speaker"}, Volume: 1, Enabled: true})
	mustConfig(t, err)
	beforeS, err := e.svc.Server(ctx, "s1")
	mustConfig(t, err)
	beforeC, err := e.svc.Client(ctx, "c1")
	mustConfig(t, err)
	beforeS.CreatedAt = beforeS.CreatedAt.UTC()
	beforeC.CreatedAt = beforeC.CreatedAt.UTC()

	sleep := time.Now().UTC().Add(2 * time.Hour).Truncate(time.Second)
	cfg := &Config{
		Version: ConfigVersion,
		Servers: []*db.Server{
			{ID: "s1", Name: "Phone 2", Protocol: "fake", Enabled: true},
			{ID: "s2", Name: "Radio", Protocol: "fake"},
		},
		Clients: []*db.Client{
			{ID: "c1", Name: "Speaker 2", Protocol: "fake", Address: "10.0.0.6:7000", Enabled: true, Volume: 0.5, SleepAt: &sleep},
			{ID: "c2", Name: "Den", Protocol: "fake", Volume: 0.25},
		},
		Routes: []*db.Route{
			{ID: "r1", Name: "Party 2", SourceName: "Phone 2", DestNames: []string{"Speaker 2"}, MixMode: "mix", Volume: 0.5, Enabled: true, Priority: 1},
			{ID: "r2", Name: "Idle", SourceName: "Radio", DestNames: []string{"Den"}, Volume: 0.3},
		},
	}
	mustConfig(t, e.svc.ImportConfig(ctx, cfg, false))

	s1, err := e.svc.Server(ctx, "s1")
	mustConfig(t, err)
	if s1.Name != "Phone 2" || !s1.CreatedAt.Equal(beforeS.CreatedAt) || !s1.UpdatedAt.After(beforeS.UpdatedAt) {
		t.Errorf("updated server = %+v; before created %v updated %v", s1, beforeS.CreatedAt, beforeS.UpdatedAt)
	}
	c1, err := e.svc.Client(ctx, "c1")
	mustConfig(t, err)
	if c1.Name != "Speaker 2" || c1.Address != "10.0.0.6:7000" || c1.Volume != 0.5 ||
		c1.SleepAt == nil || !c1.SleepAt.Equal(sleep) || !c1.CreatedAt.Equal(beforeC.CreatedAt) || !c1.UpdatedAt.After(beforeC.UpdatedAt) {
		t.Errorf("updated client = %+v; sleep want %v, before %+v", c1, sleep, beforeC)
	}
	c2, err := e.svc.Client(ctx, "c2")
	mustConfig(t, err)
	if c2.Volume != 0.25 || c2.Enabled {
		t.Errorf("new client = %+v", c2)
	}
	if servers, _ := e.svc.Servers(ctx); len(servers) != 2 {
		t.Errorf("servers = %d, want 2", len(servers))
	}
	if clients, _ := e.svc.Clients(ctx); len(clients) != 2 {
		t.Errorf("clients = %d, want 2", len(clients))
	}
	r1, err := e.svc.Route("r1")
	mustConfig(t, err)
	if r1.Name != "Party 2" || r1.SourceName != "Phone 2" || !reflect.DeepEqual(r1.DestNames, []string{"Speaker 2"}) ||
		r1.MixMode != router.MixModeMix || r1.Volume != 0.5 || r1.Priority != 1 || !r1.Enabled {
		t.Errorf("updated route = %+v", r1.Route)
	}
	r2, err := e.svc.Route("r2")
	mustConfig(t, err)
	if r2.MixMode != router.MixModeReplace || r2.Volume != 0.3 || r2.Enabled {
		t.Errorf("new route = %+v", r2.Route)
	}
	if ids := adapterIDs(e); !reflect.DeepEqual(ids, []string{"c1", "s1"}) {
		t.Errorf("adapters = %v", ids)
	}
	e.svc.sleepMu.Lock()
	_, sleeping := e.svc.sleepers["c1"]
	e.svc.sleepMu.Unlock()
	if !sleeping {
		t.Error("imported sleep timer was not scheduled")
	}

	// Without replace, records not in the document stay.
	extra := &Config{Version: ConfigVersion, Servers: []*db.Server{{ID: "s3", Name: "Aux", Protocol: "fake"}}}
	mustConfig(t, e.svc.ImportConfig(ctx, extra, false))
	if servers, _ := e.svc.Servers(ctx); len(servers) != 3 {
		t.Errorf("servers after partial import = %d, want 3", len(servers))
	}
	if clients, _ := e.svc.Clients(ctx); len(clients) != 2 {
		t.Errorf("clients after partial import = %+v", clients)
	}
	if len(e.svc.Routes()) != 2 {
		t.Errorf("routes after partial import = %+v", e.svc.Routes())
	}
	if ids := adapterIDs(e); !reflect.DeepEqual(ids, []string{"c1", "s1"}) {
		t.Errorf("adapters after partial import = %v", ids)
	}

	// With replace, records not in the document are deleted and stopped.
	final := &Config{Version: ConfigVersion, Servers: []*db.Server{{ID: "s1", Name: "Phone", Protocol: "fake", Enabled: true}}}
	mustConfig(t, e.svc.ImportConfig(ctx, final, true))
	if servers, _ := e.svc.Servers(ctx); len(servers) != 1 || servers[0].ID != "s1" || servers[0].Name != "Phone" {
		t.Errorf("servers after replace = %+v", servers)
	}
	if clients, _ := e.svc.Clients(ctx); len(clients) != 0 {
		t.Errorf("clients after replace = %+v", clients)
	}
	if routes := e.svc.Routes(); len(routes) != 0 {
		t.Errorf("stored routes after replace = %+v", routes)
	}
	if len(e.svc.Routes()) != 0 {
		t.Errorf("router routes after replace = %+v", e.svc.Routes())
	}
	if ids := adapterIDs(e); !reflect.DeepEqual(ids, []string{"s1"}) {
		t.Errorf("adapters after replace = %v", ids)
	}
	e.svc.sleepMu.Lock()
	_, sleeping = e.svc.sleepers["c1"]
	e.svc.sleepMu.Unlock()
	if sleeping {
		t.Error("sleep timer of removed client still running")
	}

	// Renaming a server without updating the routes that name it fails.
	mustConfig(t, e.svc.CreateClient(ctx, &db.Client{ID: "c1", Name: "Speaker", Protocol: "fake"}))
	_, err = e.svc.CreateRoute(ctx, router.Route{ID: "r1", Name: "Party", SourceName: "Phone", DestNames: []string{"Speaker"}, Volume: 1, Enabled: true})
	mustConfig(t, err)
	err = e.svc.ImportConfig(ctx, &Config{
		Version: ConfigVersion,
		Servers: []*db.Server{{ID: "s1", Name: "Phone X", Protocol: "fake", Enabled: true}},
	}, false)
	var invalid *InvalidError
	if !errors.As(err, &invalid) || len(invalid.Details) == 0 {
		t.Fatalf("rename without route update = %v, want InvalidError with details", err)
	}
	if invalid.Details[0].Kind != "route" || invalid.Details[0].ID != "r1" {
		t.Errorf("details = %+v", invalid.Details)
	}
	if got, _ := e.svc.Server(ctx, "s1"); got.Name != "Phone" {
		t.Errorf("server changed despite rejected import: %+v", got)
	}

	// Replacing with a route whose source and destination are gone fails.
	err = e.svc.ImportConfig(ctx, &Config{
		Version: ConfigVersion,
		Servers: []*db.Server{},
		Clients: []*db.Client{},
		Routes:  []*db.Route{{ID: "rx", Name: "Bad", SourceName: "Ghost", DestNames: []string{"Nobody"}, Volume: 1, Enabled: true}},
	}, true)
	if !errors.As(err, &invalid) || len(invalid.Details) < 2 {
		t.Fatalf("dangling route import = %v, want InvalidError with per-reference details", err)
	}
	if servers, _ := e.svc.Servers(ctx); len(servers) != 1 || servers[0].Name != "Phone" {
		t.Errorf("servers changed despite rejected replace: %+v", servers)
	}
}

type countFactory struct {
	Factory
	mu      sync.Mutex
	servers map[string]int
	clients map[string]int
}

func newCountFactory(f Factory) *countFactory {
	return &countFactory{Factory: f, servers: map[string]int{}, clients: map[string]int{}}
}

func (f *countFactory) Server(v *db.Server) (protocols.Server, error) {
	f.mu.Lock()
	f.servers[v.ID]++
	f.mu.Unlock()
	return f.Factory.Server(v)
}

func (f *countFactory) Client(v *db.Client) (protocols.Client, error) {
	f.mu.Lock()
	f.clients[v.ID]++
	f.mu.Unlock()
	return f.Factory.Client(v)
}

func (f *countFactory) count(kind, id string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	if kind == "server" {
		return f.servers[id]
	}
	return f.clients[id]
}

func TestConfigImportVolumeAndSleepWithoutReconnect(t *testing.T) {
	e := newEnv(t, "")
	ctx := context.Background()
	mustConfig(t, e.svc.CreateServer(ctx, &db.Server{ID: "s1", Name: "Phone", Protocol: "fake", Enabled: true}))
	mustConfig(t, e.svc.CreateClient(ctx, &db.Client{ID: "c1", Name: "Speaker", Protocol: "fake", Enabled: true}))
	cf := newCountFactory(e.svc.factory)
	e.svc.factory = cf

	sleep := time.Now().UTC().Add(time.Hour).Truncate(time.Second)
	mustConfig(t, e.svc.ImportConfig(ctx, &Config{
		Version: ConfigVersion,
		Servers: []*db.Server{{ID: "s1", Name: "Phone", Protocol: "fake", Enabled: true}},
		Clients: []*db.Client{{ID: "c1", Name: "Speaker", Protocol: "fake", Enabled: true, Volume: 0.3, SleepAt: &sleep}},
		Routes:  []*db.Route{},
	}, false))
	if got := cf.count("server", "s1"); got != 1 {
		t.Errorf("unchanged server built %d times, want 1 (validation only)", got)
	}
	if got := cf.count("client", "c1"); got != 1 {
		t.Errorf("client changed only in volume/sleep built %d times, want 1 (validation only)", got)
	}
	c1, err := e.svc.Client(ctx, "c1")
	mustConfig(t, err)
	if c1.Volume != 0.3 || c1.SleepAt == nil || !c1.SleepAt.Equal(sleep) {
		t.Errorf("client = %+v", c1)
	}
	e.svc.sleepMu.Lock()
	_, sleeping := e.svc.sleepers["c1"]
	e.svc.sleepMu.Unlock()
	if !sleeping {
		t.Error("sleep timer not scheduled")
	}

	mustConfig(t, e.svc.ImportConfig(ctx, &Config{
		Version: ConfigVersion,
		Servers: []*db.Server{{ID: "s1", Name: "Phone", Protocol: "fake", Enabled: true}},
		Clients: []*db.Client{{ID: "c1", Name: "Speaker", Protocol: "fake", Enabled: true, Volume: 0.3}},
		Routes:  []*db.Route{},
	}, false))
	if cf.count("server", "s1") != 2 || cf.count("client", "c1") != 2 {
		t.Errorf("unchanged adapters rebuilt again: server %d, client %d", cf.count("server", "s1"), cf.count("client", "c1"))
	}
	e.svc.sleepMu.Lock()
	_, sleeping = e.svc.sleepers["c1"]
	e.svc.sleepMu.Unlock()
	if sleeping {
		t.Error("cleared sleep timer still running")
	}

	// Changing the name does rebuild the client.
	mustConfig(t, e.svc.ImportConfig(ctx, &Config{
		Version: ConfigVersion,
		Servers: []*db.Server{{ID: "s1", Name: "Phone", Protocol: "fake", Enabled: true}},
		Clients: []*db.Client{{ID: "c1", Name: "Speaker 2", Protocol: "fake", Enabled: true, Volume: 0.3}},
		Routes:  []*db.Route{},
	}, false))
	if cf.count("server", "s1") != 3 {
		t.Errorf("unchanged server built %d times, want 3", cf.count("server", "s1"))
	}
	if got := cf.count("client", "c1"); got != 4 {
		t.Errorf("changed client built %d times, want 4 (two validations plus two starts)", got)
	}
	if got, _ := e.svc.Client(ctx, "c1"); got.Name != "Speaker 2" {
		t.Errorf("client name = %q", got.Name)
	}
}

func TestConfigImportInvalidLeavesStateUnchanged(t *testing.T) {
	e := newEnv(t, "")
	ctx := context.Background()
	mustConfig(t, e.svc.CreateServer(ctx, &db.Server{ID: "s1", Name: "Phone", Protocol: "fake", Enabled: true}))
	mustConfig(t, e.svc.CreateClient(ctx, &db.Client{ID: "c1", Name: "Speaker", Protocol: "fake", Enabled: true}))
	_, err := e.svc.CreateRoute(ctx, router.Route{ID: "r1", Name: "Party", SourceName: "Phone", DestNames: []string{"Speaker"}, Volume: 1, Enabled: true})
	mustConfig(t, err)
	mustConfig(t, e.db.SetClientPairing(ctx, "c1", `{"pk":"secret"}`))

	beforeS, err := e.db.ListServers(ctx)
	mustConfig(t, err)
	beforeC, err := e.db.ListClients(ctx)
	mustConfig(t, err)
	beforeR, err := e.db.ListRoutes(ctx)
	mustConfig(t, err)
	beforeAdapters := adapterIDs(e)
	beforeRoutes := len(e.svc.Routes())

	type invalidCase struct {
		name       string
		cfg        *Config
		modes      []bool
		minDetails int
		check      func(t *testing.T, err *InvalidError)
	}
	v := func(cfg *Config) *Config {
		cfg.Version = ConfigVersion
		return cfg
	}
	both := []bool{false, true}
	cases := []invalidCase{
		{name: "nil config", cfg: nil, modes: both},
		{name: "wrong version", cfg: &Config{Version: 2}, modes: both},
		{name: "missing version", cfg: &Config{}, modes: both},
		{name: "null server", cfg: v(&Config{Servers: []*db.Server{nil}}), modes: both, minDetails: 1},
		{name: "server without id", cfg: v(&Config{Servers: []*db.Server{{Name: "x", Protocol: "fake"}}}), modes: both, minDetails: 1},
		{name: "server without name", cfg: v(&Config{Servers: []*db.Server{{ID: "x", Protocol: "fake"}}}), modes: both, minDetails: 1,
			check: func(t *testing.T, ie *InvalidError) {
				if ie.Details[0].Code != "name_required" {
					t.Errorf("code = %q", ie.Details[0].Code)
				}
			}},
		{name: "server without protocol", cfg: v(&Config{Servers: []*db.Server{{ID: "x", Name: "x"}}}), modes: both, minDetails: 1},
		{name: "server bad protocol", cfg: v(&Config{Servers: []*db.Server{{ID: "x", Name: "x", Protocol: "nope"}}}), modes: both, minDetails: 1},
		{name: "server bad id", cfg: v(&Config{Servers: []*db.Server{{ID: "a/b", Name: "x", Protocol: "fake"}}}), modes: both, minDetails: 1,
			check: func(t *testing.T, ie *InvalidError) {
				if ie.Details[0].Code != "bad_id" {
					t.Errorf("code = %q", ie.Details[0].Code)
				}
			}},
		{name: "duplicate server id", cfg: v(&Config{Servers: []*db.Server{
			{ID: "dup", Name: "a", Protocol: "fake"},
			{ID: "dup", Name: "b", Protocol: "fake"},
		}}), modes: both, minDetails: 1},
		{name: "null client", cfg: v(&Config{Clients: []*db.Client{nil}}), modes: both, minDetails: 1},
		{name: "client without id", cfg: v(&Config{Clients: []*db.Client{{Name: "x", Protocol: "fake"}}}), modes: both, minDetails: 1},
		{name: "client without name", cfg: v(&Config{Clients: []*db.Client{{ID: "x", Protocol: "fake"}}}), modes: both, minDetails: 1},
		{name: "client bad protocol", cfg: v(&Config{Clients: []*db.Client{{ID: "x", Name: "x", Protocol: "nope"}}}), modes: both, minDetails: 1},
		{name: "client volume too high", cfg: v(&Config{Clients: []*db.Client{{ID: "x", Name: "x", Protocol: "fake", Volume: 1.5}}}), modes: both, minDetails: 1},
		{name: "client volume negative", cfg: v(&Config{Clients: []*db.Client{{ID: "x", Name: "x", Protocol: "fake", Volume: -0.1}}}), modes: both, minDetails: 1},
		{name: "duplicate client id", cfg: v(&Config{Clients: []*db.Client{
			{ID: "dup", Name: "a", Protocol: "fake"},
			{ID: "dup", Name: "b", Protocol: "fake"},
		}}), modes: both, minDetails: 1},
		{name: "id shared by server and client", cfg: v(&Config{
			Servers: []*db.Server{{ID: "x", Name: "a", Protocol: "fake"}},
			Clients: []*db.Client{{ID: "x", Name: "b", Protocol: "fake"}},
		}), modes: both, minDetails: 1},
		{name: "client reuses existing server id", cfg: v(&Config{
			Clients: []*db.Client{{ID: "s1", Name: "b", Protocol: "fake"}},
		}), modes: []bool{false}, minDetails: 1},
		{name: "null route", cfg: v(&Config{Routes: []*db.Route{nil}}), modes: both, minDetails: 1},
		{name: "route without id", cfg: v(&Config{Routes: []*db.Route{{
			Name: "r", SourceName: "Phone", DestNames: []string{"Speaker"}, Volume: 1,
		}}}), modes: both, minDetails: 1},
		{name: "route without source", cfg: v(&Config{Routes: []*db.Route{{
			ID: "rx", Name: "r", DestNames: []string{"Speaker"}, Volume: 1,
		}}}), modes: both, minDetails: 1,
			check: func(t *testing.T, ie *InvalidError) {
				if ie.Details[0].Code != "route_source_required" {
					t.Errorf("code = %q", ie.Details[0].Code)
				}
			}},
		{name: "route without destinations", cfg: v(&Config{Routes: []*db.Route{{
			ID: "rx", Name: "r", SourceName: "Phone", Volume: 1,
		}}}), modes: both, minDetails: 1},
		{name: "route volume out of range", cfg: v(&Config{Routes: []*db.Route{{
			ID: "rx", Name: "r", SourceName: "Phone", DestNames: []string{"Speaker"}, Volume: 2,
		}}}), modes: both, minDetails: 1,
			check: func(t *testing.T, ie *InvalidError) {
				if ie.Details[0].Code != "route_volume_range" {
					t.Errorf("code = %q", ie.Details[0].Code)
				}
			}},
		{name: "route bad mix mode", cfg: v(&Config{Routes: []*db.Route{{
			ID: "rx", Name: "r", SourceName: "Phone", DestNames: []string{"Speaker"}, MixMode: "weird", Volume: 1,
		}}}), modes: both, minDetails: 1},
		{name: "route unknown references", cfg: v(&Config{Routes: []*db.Route{{
			ID: "rx", Name: "r", SourceName: "Ghost", DestNames: []string{"Nobody"}, Volume: 1,
		}}}), modes: both, minDetails: 2,
			check: func(t *testing.T, ie *InvalidError) {
				var code, dest bool
				for _, d := range ie.Details {
					if d.Code == "source_unknown" {
						code = true
					}
					if strings.Contains(d.Error, "Nobody") {
						dest = true
					}
				}
				if !code || !dest {
					t.Errorf("details = %+v", ie.Details)
				}
			}},
		{name: "duplicate route id", cfg: v(&Config{Routes: []*db.Route{
			{ID: "rx", Name: "a", SourceName: "Phone", DestNames: []string{"Speaker"}, Volume: 1},
			{ID: "rx", Name: "b", SourceName: "Phone", DestNames: []string{"Speaker"}, Volume: 1},
		}}), modes: both, minDetails: 1},
		{name: "route reuses existing client id", cfg: v(&Config{Routes: []*db.Route{{
			ID: "c1", Name: "r", SourceName: "Phone", DestNames: []string{"Speaker"}, Volume: 1,
		}}}), modes: []bool{false}, minDetails: 1},
		{name: "rename referenced server without updating route", cfg: v(&Config{
			Servers: []*db.Server{{ID: "s1", Name: "Phone X", Protocol: "fake", Enabled: true}},
		}), modes: []bool{false}, minDetails: 1,
			check: func(t *testing.T, ie *InvalidError) {
				d := ie.Details[0]
				if d.Kind != "route" || d.ID != "r1" || d.Code != "source_unknown" {
					t.Errorf("detail = %+v", d)
				}
			}},
		{name: "replace drops referenced server", cfg: v(&Config{
			Servers: []*db.Server{},
			Clients: []*db.Client{},
			Routes: []*db.Route{{
				ID: "r1", Name: "Party", SourceName: "Phone", DestNames: []string{"Speaker"}, Volume: 1, Enabled: true,
			}},
		}), modes: []bool{true}, minDetails: 2},
		{name: "several bad records", cfg: v(&Config{
			Servers: []*db.Server{
				{},
				{ID: "x", Name: "Ok", Protocol: "nope"},
			},
			Clients: []*db.Client{{ID: "c", Name: "C", Protocol: "fake", Volume: 3}},
			Routes: []*db.Route{
				nil,
				{ID: "r", Name: "R", SourceName: "Ghost", DestNames: []string{"Nobody"}, Volume: 1},
			},
		}), modes: both, minDetails: 5,
			check: func(t *testing.T, ie *InvalidError) {
				kinds := map[string]int{}
				for _, d := range ie.Details {
					kinds[d.Kind]++
				}
				if kinds["server"] < 2 || kinds["client"] < 1 || kinds["route"] < 2 {
					t.Errorf("details by kind = %v: %+v", kinds, ie.Details)
				}
				if first := ie.Details[0]; first.Kind != "server" || first.Index != 0 {
					t.Errorf("first detail = %+v", first)
				}
			}},
	}

	unchanged := func(t *testing.T) {
		t.Helper()
		afterS, err := e.db.ListServers(ctx)
		mustConfig(t, err)
		afterC, err := e.db.ListClients(ctx)
		mustConfig(t, err)
		afterR, err := e.db.ListRoutes(ctx)
		mustConfig(t, err)
		if !reflect.DeepEqual(afterS, beforeS) {
			t.Errorf("servers changed: %+v", afterS)
		}
		if !reflect.DeepEqual(afterC, beforeC) {
			t.Errorf("clients changed: %+v", afterC)
		}
		if !reflect.DeepEqual(afterR, beforeR) {
			t.Errorf("routes changed: %+v", afterR)
		}
		if ids := adapterIDs(e); !reflect.DeepEqual(ids, beforeAdapters) {
			t.Errorf("adapters changed: %v -> %v", beforeAdapters, ids)
		}
		if n := len(e.svc.Routes()); n != beforeRoutes {
			t.Errorf("router routes changed: %d -> %d", beforeRoutes, n)
		}
	}

	for _, tc := range cases {
		modes := tc.modes
		if len(modes) == 0 {
			modes = both
		}
		for _, replace := range modes {
			t.Run(fmt.Sprintf("%s/replace=%v", tc.name, replace), func(t *testing.T) {
				err := e.svc.ImportConfig(ctx, tc.cfg, replace)
				var ie *InvalidError
				if !errors.As(err, &ie) {
					t.Fatalf("ImportConfig = %v, want *InvalidError", err)
				}
				if tc.minDetails == 0 {
					if len(ie.Details) != 0 {
						t.Errorf("unexpected details: %+v", ie.Details)
					}
				} else {
					if len(ie.Details) < tc.minDetails {
						t.Errorf("details = %+v, want at least %d", ie.Details, tc.minDetails)
					}
					if !strings.HasPrefix(ie.Reason, "invalid config:") {
						t.Errorf("reason = %q", ie.Reason)
					}
					for _, d := range ie.Details {
						if d.Kind == "" || d.Error == "" {
							t.Errorf("incomplete detail: %+v", d)
						}
					}
				}
				if tc.check != nil {
					tc.check(t, ie)
				}
				unchanged(t)
			})
		}
	}
}
