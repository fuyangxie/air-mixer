package service

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/yeixio/air-mixer/internal/db"
	"github.com/yeixio/air-mixer/internal/router"
)

// ConfigVersion is the version of the configuration export format.
const ConfigVersion = 1

// Config is one exported or imported configuration document: every stored
// server, client and route. Client pairing secrets are never exported.
type Config struct {
	Version int          `json:"version"`
	Servers []*db.Server `json:"servers"`
	Clients []*db.Client `json:"clients"`
	Routes  []*db.Route  `json:"routes"`
}

// ConfigRecordError describes one invalid record in an imported
// configuration.
type ConfigRecordError struct {
	Kind   string         `json:"kind"`
	Index  int            `json:"index"`
	ID     string         `json:"id,omitempty"`
	Error  string         `json:"error"`
	Code   string         `json:"code,omitempty"`
	Params map[string]any `json:"params,omitempty"`
}

// ExportConfig returns the stored configuration as one document. Pairing
// keys are left out; Paired says only whether an existing client has them.
func (s *Service) ExportConfig(ctx context.Context) (*Config, error) {
	servers, err := s.db.ListServers(ctx)
	if err != nil {
		return nil, err
	}
	clients, err := s.db.ListClients(ctx)
	if err != nil {
		return nil, err
	}
	for _, v := range clients {
		v.Paired = v.Pairing != ""
		v.Pairing = ""
	}
	routes, err := s.db.ListRoutes(ctx)
	if err != nil {
		return nil, err
	}
	if servers == nil {
		servers = []*db.Server{}
	}
	if clients == nil {
		clients = []*db.Client{}
	}
	if routes == nil {
		routes = []*db.Route{}
	}
	return &Config{Version: ConfigVersion, Servers: servers, Clients: clients, Routes: routes}, nil
}

type configSnapshot struct {
	servers map[string]*db.Server
	clients map[string]*db.Client
	routes  map[string]*db.Route
}

func newConfigSnapshot(servers []*db.Server, clients []*db.Client, routes []*db.Route) *configSnapshot {
	snap := &configSnapshot{
		servers: make(map[string]*db.Server, len(servers)),
		clients: make(map[string]*db.Client, len(clients)),
		routes:  make(map[string]*db.Route, len(routes)),
	}
	for _, v := range servers {
		if v != nil {
			snap.servers[v.ID] = v
		}
	}
	for _, v := range clients {
		if v != nil {
			snap.clients[v.ID] = v
		}
	}
	for _, v := range routes {
		if v != nil {
			snap.routes[v.ID] = v
		}
	}
	return snap
}

// ImportConfig validates and loads a configuration document. Records are
// upserted by ID (existing ones keep their creation time and pairing keys);
// with replace, stored records not in the document are deleted. Validation
// covers every record and route reference before anything is changed.
func (s *Service) ImportConfig(ctx context.Context, cfg *Config, replace bool) error {
	if cfg == nil {
		return invalid("config is required")
	}
	if cfg.Version != ConfigVersion {
		return invalid("unsupported config version %d; expected %d", cfg.Version, ConfigVersion)
	}

	oldServers, err := s.db.ListServers(ctx)
	if err != nil {
		return err
	}
	oldClients, err := s.db.ListClients(ctx)
	if err != nil {
		return err
	}
	oldRoutes, err := s.db.ListRoutes(ctx)
	if err != nil {
		return err
	}
	old := newConfigSnapshot(oldServers, oldClients, oldRoutes)
	next := &configSnapshot{
		servers: make(map[string]*db.Server),
		clients: make(map[string]*db.Client),
		routes:  make(map[string]*db.Route),
	}
	if !replace {
		for id, v := range old.servers {
			next.servers[id] = v
		}
		for id, v := range old.clients {
			next.clients[id] = v
		}
		for id, v := range old.routes {
			next.routes[id] = v
		}
	}

	var errs []ConfigRecordError
	add := func(kind string, index int, id string, err error) {
		re := ConfigRecordError{Kind: kind, Index: index, ID: id, Error: err.Error()}
		var invalid *InvalidError
		if errors.As(err, &invalid) {
			re.Error, re.Code, re.Params = invalid.Reason, invalid.Code, invalid.Params
		}
		errs = append(errs, re)
	}
	type idRef struct {
		kind  string
		index int
	}
	incomingIDs := map[string]idRef{}
	claimID := func(kind string, index int, id string) {
		if prev, ok := incomingIDs[id]; ok {
			add(kind, index, id, invalid("id is also used by %s[%d] in this document", prev.kind, prev.index))
			return
		}
		incomingIDs[id] = idRef{kind: kind, index: index}
	}

	for i, v := range cfg.Servers {
		if v == nil {
			add("server", i, "", invalid("server is null"))
			continue
		}
		valid := true
		if v.ID == "" {
			add("server", i, "", invalid("id is required"))
			valid = false
		} else {
			claimID("server", i, v.ID)
			next.servers[v.ID] = v
		}
		if err := validateCommon(v.ID, v.Name, v.Protocol); err != nil {
			add("server", i, v.ID, err)
			valid = false
		}
		if valid {
			if _, err := s.factory.Server(v); err != nil {
				add("server", i, v.ID, err)
			}
		}
	}

	for i, v := range cfg.Clients {
		if v == nil {
			add("client", i, "", invalid("client is null"))
			continue
		}
		valid := true
		if v.ID == "" {
			add("client", i, "", invalid("id is required"))
			valid = false
		} else {
			claimID("client", i, v.ID)
			next.clients[v.ID] = v
		}
		if err := validateCommon(v.ID, v.Name, v.Protocol); err != nil {
			add("client", i, v.ID, err)
			valid = false
		}
		if v.Volume < 0 || v.Volume > 1 {
			add("client", i, v.ID, invalid("volume %v is outside 0..1", v.Volume))
			valid = false
		}
		if valid {
			if _, err := s.factory.Client(v); err != nil {
				add("client", i, v.ID, err)
			}
		}
	}

	routeOrigins := map[string]int{}
	for i, v := range cfg.Routes {
		if v == nil {
			add("route", i, "", invalid("route is null"))
			continue
		}
		if v.MixMode == "" {
			v.MixMode = string(router.MixModeReplace)
		}
		if v.ID != "" {
			claimID("route", i, v.ID)
			next.routes[v.ID] = v
			routeOrigins[v.ID] = i
		}
		if err := checkRoute(toRouter(v)); err != nil {
			add("route", i, v.ID, err)
		}
	}

	seenFinal := map[string]string{}
	for _, id := range slices.Sorted(maps.Keys(next.servers)) {
		seenFinal[id] = "server"
	}
	for _, id := range slices.Sorted(maps.Keys(next.clients)) {
		if kind, ok := seenFinal[id]; ok {
			add("config", -1, id, invalid("id is used by both a %s and a client", kind))
		}
		seenFinal[id] = "client"
	}
	for _, id := range slices.Sorted(maps.Keys(next.routes)) {
		if kind, ok := seenFinal[id]; ok {
			add("config", -1, id, invalid("id is used by both a %s and a route", kind))
		}
		seenFinal[id] = "route"
	}

	serverNames := make(map[string]bool, len(next.servers))
	for _, v := range next.servers {
		serverNames[v.Name] = true
	}
	clientNames := make(map[string]bool, len(next.clients))
	for _, v := range next.clients {
		clientNames[v.Name] = true
	}
	for _, id := range slices.Sorted(maps.Keys(next.routes)) {
		v := next.routes[id]
		index := -1
		if i, ok := routeOrigins[id]; ok {
			index = i
		}
		if !serverNames[v.SourceName] {
			add("route", index, v.ID, invalidCode("source_unknown", map[string]any{"source": v.SourceName}))
		}
		for _, name := range v.DestNames {
			if !clientNames[name] {
				add("route", index, v.ID, invalid("destination %q is not a client", name))
			}
		}
	}

	if len(errs) > 0 {
		return invalidConfig(errs)
	}

	if err := s.db.ApplyConfig(ctx, cfg.Servers, cfg.Clients, cfg.Routes, replace); err != nil {
		return err
	}
	// Re-read the stored records so the runtime gets what the database kept,
	// such as pairing keys and creation times of existing clients.
	savedServers, err := s.db.ListServers(ctx)
	if err != nil {
		return err
	}
	savedClients, err := s.db.ListClients(ctx)
	if err != nil {
		return err
	}
	savedRoutes, err := s.db.ListRoutes(ctx)
	if err != nil {
		return err
	}
	saved := newConfigSnapshot(savedServers, savedClients, savedRoutes)
	if err := s.reconcileConfigRuntime(ctx, old, saved); err != nil {
		return fmt.Errorf("config imported, but the running system did not follow: %w", err)
	}
	s.log.Info("configuration imported", "servers", len(cfg.Servers), "clients", len(cfg.Clients), "routes", len(cfg.Routes), "replace", replace)
	return nil
}

func invalidConfig(errs []ConfigRecordError) error {
	parts := make([]string, 0, len(errs))
	for _, e := range errs {
		section := e.Kind + "s"
		if e.Kind == "config" {
			section = "config"
		} else if e.Index >= 0 {
			section = fmt.Sprintf("%ss[%d]", e.Kind, e.Index)
		}
		if e.ID != "" {
			section += fmt.Sprintf(" (%s)", e.ID)
		}
		parts = append(parts, section+": "+e.Error)
	}
	return &InvalidError{Reason: "invalid config: " + strings.Join(parts, "; "), Details: errs}
}

func serverRuntimeChanged(a, b *db.Server) bool {
	return a.Name != b.Name || a.Protocol != b.Protocol || a.Enabled != b.Enabled || a.Config != b.Config
}

func clientRuntimeChanged(a, b *db.Client) bool {
	return a.Name != b.Name || a.Protocol != b.Protocol || a.Address != b.Address || a.Enabled != b.Enabled || a.Config != b.Config
}

func routeSpec(v *db.Route) router.Route {
	r := toRouter(v)
	if r.MixMode == "" {
		r.MixMode = router.MixModeReplace
	}
	return r
}

func routeRuntimeChanged(a, b *db.Route) bool {
	x, y := routeSpec(a), routeSpec(b)
	return x.Name != y.Name || x.SourceName != y.SourceName || !slices.Equal(x.DestNames, y.DestNames) ||
		x.MixMode != y.MixMode || x.Volume != y.Volume || x.Enabled != y.Enabled || x.Priority != y.Priority
}

func sleepsEqual(a, b *time.Time) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return a.Equal(*b)
}

func (s *Service) reconcileConfigRuntime(ctx context.Context, old, next *configSnapshot) error {
	var errs []error

	// Remove routes that are no longer in the configuration first, so
	// nothing keeps playing through a device while it is removed.
	for id := range old.routes {
		if _, ok := next.routes[id]; ok {
			continue
		}
		if err := s.router.RemoveRoute(id); err != nil && !errors.Is(err, router.ErrNotFound) {
			errs = append(errs, fmt.Errorf("remove route %q: %w", id, err))
		}
	}

	for id, prev := range old.servers {
		v, ok := next.servers[id]
		if !ok || serverRuntimeChanged(prev, v) {
			s.stopServer(id)
		}
	}
	for id, prev := range old.clients {
		v, ok := next.clients[id]
		if !ok {
			s.stopClient(id)
			s.scheduleSleep(id, nil)
			s.CancelPairing(id)
			s.router.SetSinkVolume(id, 1)
			s.router.SetSinkDelay(id, 0)
			s.router.SetSinkLatency(id, 0, false)
			continue
		}
		if clientRuntimeChanged(prev, v) {
			s.stopClient(id)
		}
	}

	for _, id := range slices.Sorted(maps.Keys(next.servers)) {
		v := next.servers[id]
		prev, existed := old.servers[id]
		if existed && !serverRuntimeChanged(prev, v) {
			continue
		}
		if !v.Enabled {
			continue
		}
		if err := s.startServer(ctx, v); err != nil {
			errs = append(errs, fmt.Errorf("start server %q: %w", id, err))
			s.log.Error("start imported server", "id", id, "err", err)
		}
	}

	for _, id := range slices.Sorted(maps.Keys(next.clients)) {
		v := next.clients[id]
		prev, existed := old.clients[id]
		if existed && !clientRuntimeChanged(prev, v) {
			if prev.Volume != v.Volume {
				s.applyVolume(id, v.Volume)
			}
			if !sleepsEqual(prev.SleepAt, v.SleepAt) {
				s.scheduleSleep(id, v.SleepAt)
			}
			continue
		}
		if v.Enabled {
			if err := s.startClient(v); err != nil {
				errs = append(errs, fmt.Errorf("start client %q: %w", id, err))
				s.log.Error("start imported client", "id", id, "err", err)
			}
		} else {
			s.applyVolume(id, v.Volume)
		}
		if !existed || !sleepsEqual(prev.SleepAt, v.SleepAt) {
			s.scheduleSleep(id, v.SleepAt)
		}
	}

	for _, id := range slices.Sorted(maps.Keys(next.routes)) {
		v := next.routes[id]
		prev, existed := old.routes[id]
		want := routeSpec(v)
		var err error
		switch {
		case !existed:
			err = s.router.AddRoute(want)
			if errors.Is(err, router.ErrExists) {
				err = s.router.UpdateRoute(want)
			}
		case routeRuntimeChanged(prev, v):
			err = s.router.UpdateRoute(want)
			if errors.Is(err, router.ErrNotFound) {
				err = s.router.AddRoute(want)
			}
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("apply route %q: %w", id, err))
		}
	}

	return errors.Join(errs...)
}
