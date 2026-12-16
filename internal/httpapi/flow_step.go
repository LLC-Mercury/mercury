package httpapi

import (
	"errors"
	"net/http"

	"mercury/internal/flow"
)

// runFlowStep runs one node of the draft with values the editor supplies.
func (s *Server) runFlowStep(w http.ResponseWriter, r *http.Request) {
	var in flow.StepInput
	if err := decodeJSON(r, &in); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	res, err := s.d.Flows.RunStep(r.Context(), r.PathValue("orbitID"), accountID(r), r.PathValue("flowID"), r.PathValue("nodeID"), in)
	if err != nil {
		var sr *flow.StepRefusedError
		if errors.As(err, &sr) {
			writeError(w, http.StatusUnprocessableEntity, sr.ErrorCode(), sr.Error())
			return
		}
		s.flowError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) flowVersion(w http.ResponseWriter, r *http.Request) {
	v, err := s.d.Flows.Version(r.Context(), r.PathValue("orbitID"), accountID(r), r.PathValue("flowID"), r.PathValue("versionID"))
	if err != nil {
		s.flowError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, v)
}
