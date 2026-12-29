package api

import (
	"net/http"
	"strconv"

	"github.com/yeixio/air-mixer/internal/service"
)

// exportConfig returns every server, client and route as one document.
func (a *API) exportConfig(w http.ResponseWriter, r *http.Request) {
	cfg, err := a.svc.ExportConfig(r.Context())
	if err != nil {
		a.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, cfg)
}

// importConfig validates and loads a configuration document exported by
// exportConfig. With ?replace=true, records not in the document are deleted.
func (a *API) importConfig(w http.ResponseWriter, r *http.Request) {
	replace := false
	if raw := r.URL.Query().Get("replace"); raw != "" {
		v, err := strconv.ParseBool(raw)
		if err != nil {
			writeError(w, http.StatusBadRequest, "replace must be true or false")
			return
		}
		replace = v
	}
	var cfg service.Config
	if !decode(w, r, &cfg) {
		return
	}
	if err := a.svc.ImportConfig(r.Context(), &cfg, replace); err != nil {
		a.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]int{
		"servers": len(cfg.Servers),
		"clients": len(cfg.Clients),
		"routes":  len(cfg.Routes),
	})
}
