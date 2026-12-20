package server

import (
	"net/http"

	"github.com/hive-controls/ops-cockpit/internal/auth"
	"github.com/hive-controls/ops-cockpit/internal/httpapi"
	"github.com/hive-controls/ops-kit/cockpitapi"
)

// metaHandler serves GET /v1/meta (an auth.Optional route): the short form
// {contract_version, mode} to an anonymous caller, the full cockpitapi.Meta
// to the read tier or above. caps are the features' capabilities, sorted;
// an empty list is omitted from the JSON, as the contract specifies.
func metaHandler(mode, version string, caps []string) http.Handler {
	if len(caps) == 0 {
		caps = nil
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		meta := cockpitapi.Meta{ContractVersion: cockpitapi.ContractVersion, Mode: mode}
		if p, ok := httpapi.PrincipalFrom(r.Context()); ok && p.Satisfies(auth.RequireRead) {
			meta.ServerVersion = version
			meta.Capabilities = append([]string(nil), caps...)
		}
		httpapi.WriteJSON(w, http.StatusOK, meta)
	})
}
