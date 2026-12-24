package admin

import (
	"fmt"
	"net/http"
)

func (a *Admin) handleErasureStatus(w http.ResponseWriter, r *http.Request) {
	st, _ := a.Store.Settings()
	layout := "2+1 XOR (data shards e0/e1 + parity ep)"
	if st.ErasureMode == "rs" {
		data, parity := st.ErasureDataShards, st.ErasureParityShards
		if data == 0 {
			data = 4
		}
		if parity == 0 {
			parity = 2
		}
		layout = "reed-solomon %d+%d (nodes=%d)"
	}
	resp := map[string]any{
		"enabled": st.ErasureParity > 0,
		"parity":  st.ErasureParity,
		"mode":    st.ErasureMode,
		"layout":  layout,
	}
	if st.ErasureMode == "rs" {
		data, parity := st.ErasureDataShards, st.ErasureParityShards
		if data == 0 {
			data = 4
		}
		if parity == 0 {
			parity = 2
		}
		resp["dataShards"] = data
		resp["parityShards"] = parity
		resp["layout"] = fmt.Sprintf(layout, data, parity, len(st.ErasureNodes))
		resp["nodes"] = st.ErasureNodes
	}
	writeJSON(w, http.StatusOK, resp)
}

func (a *Admin) handleErasureHeal(w http.ResponseWriter, r *http.Request) {
	repaired, err := a.Store.HealErasure()
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"repaired": repaired})
}
