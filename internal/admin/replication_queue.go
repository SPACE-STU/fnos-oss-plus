package admin

import (
	"fnososs/internal/store"
	"net/http"
)

func (a *Admin) handleListReplicationJobs(w http.ResponseWriter, r *http.Request) {
	jobs, err := a.Store.ListReplicationJobs()
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": jobs})
}

func (a *Admin) handleRetryReplicationJobs(w http.ResponseWriter, r *http.Request) {
	n, err := a.Store.RetryReplicationJobs()
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"scheduled": n, "items": []store.ReplicationJob{}})
}
