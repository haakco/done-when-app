package api

import (
	"net/http"

	"github.com/haakco/done-when-app/server/internal/service"
)

func (s *Server) handleCreateRun(w http.ResponseWriter, r *http.Request) {
	owner, ok := ownerOrFail(w, r)
	if !ok {
		return
	}
	var req CreateRunRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	run, events, err := s.svc.CreateRun(r.Context(), owner, service.CreateRunInput{
		ID:                   req.ID,
		TemplateID:           req.TemplateID,
		TemplateHash:         req.TemplateHash,
		ResolvedTemplateYAML: req.ResolvedTemplateYAML,
		StartedAt:            req.StartedAt,
		DurationMinutes:      req.DurationMinutes,
		InitialEventID:       req.InitialEventID,
		InitialPath:          req.InitialPath,
		InitialTimestamp:     req.InitialTimestamp,
	})
	if err != nil {
		s.writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, CreateRunResponse{
		Run:        run,
		Events:     events,
		ServerTime: s.svc.ServerTime(),
	})
}

func (s *Server) handleGetRun(w http.ResponseWriter, r *http.Request) {
	owner, ok := ownerOrFail(w, r)
	if !ok {
		return
	}
	sinceSeq, valid := parseSinceSeq(r)
	if !valid {
		writeError(w, http.StatusBadRequest, "invalid_input", "sinceSeq must be a non-negative integer")
		return
	}
	snap, err := s.svc.GetRun(r.Context(), owner, r.PathValue("id"), sinceSeq)
	if err != nil {
		s.writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, snap)
}

func (s *Server) handleGetSharedRun(w http.ResponseWriter, r *http.Request) {
	sinceSeq, valid := parseSinceSeq(r)
	if !valid {
		writeError(w, http.StatusBadRequest, "invalid_input", "sinceSeq must be a non-negative integer")
		return
	}
	snap, err := s.svc.GetRunByShareToken(r.Context(), r.PathValue("token"), sinceSeq)
	if err != nil {
		s.writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, snap)
}

func (s *Server) handleUpdateBounds(w http.ResponseWriter, r *http.Request) {
	owner, ok := ownerOrFail(w, r)
	if !ok {
		return
	}
	var req UpdateBoundsRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	run, err := s.svc.UpdateBounds(r.Context(), owner, service.UpdateBoundsInput{
		RunID:           r.PathValue("id"),
		StartedAt:       req.StartedAt,
		DurationMinutes: req.DurationMinutes,
	})
	if err != nil {
		s.writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, RunResponse{
		Run:        run,
		ServerTime: s.svc.ServerTime(),
	})
}

func (s *Server) handleAppendEvents(w http.ResponseWriter, r *http.Request) {
	owner, ok := ownerOrFail(w, r)
	if !ok {
		return
	}
	var req AppendEventsRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	inputs := make([]service.AppendEventInput, len(req.Events))
	for i, ev := range req.Events {
		inputs[i] = service.AppendEventInput{
			ID:        ev.ID,
			Path:      ev.Path,
			EventType: ev.EventType,
			Timestamp: ev.Timestamp,
		}
	}
	events, changeSeq, err := s.svc.AppendEvents(r.Context(), owner, r.PathValue("id"), inputs)
	if err != nil {
		s.writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, AppendEventsResponse{
		Events:     events,
		ChangeSeq:  changeSeq,
		ServerTime: s.svc.ServerTime(),
	})
}

func (s *Server) handleUpsertNote(w http.ResponseWriter, r *http.Request) {
	owner, ok := ownerOrFail(w, r)
	if !ok {
		return
	}
	var req UpsertNoteRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	note, changeSeq, err := s.svc.UpsertNote(r.Context(), owner, service.UpsertNoteInput{
		RunID:        r.PathValue("id"),
		NoteID:       r.PathValue("noteId"),
		Path:         req.Path,
		Kind:         req.Kind,
		Body:         req.Body,
		BaseRevision: req.BaseRevision,
		Revision:     req.Revision,
	})
	if err != nil {
		s.writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, NoteResponse{
		Note:       note,
		ChangeSeq:  changeSeq,
		ServerTime: s.svc.ServerTime(),
	})
}

func (s *Server) handleUpsertRollCall(w http.ResponseWriter, r *http.Request) {
	owner, ok := ownerOrFail(w, r)
	if !ok {
		return
	}
	var req UpsertRollCallRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	rc, changeSeq, err := s.svc.UpsertRollCall(r.Context(), owner, service.UpsertRollCallInput{
		RunID:        r.PathValue("id"),
		Data:         req.Data,
		BaseRevision: req.BaseRevision,
		Revision:     req.Revision,
	})
	if err != nil {
		s.writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, RollCallResponse{
		RollCall:   rc,
		ChangeSeq:  changeSeq,
		ServerTime: s.svc.ServerTime(),
	})
}

func (s *Server) handleUpdateRatings(w http.ResponseWriter, r *http.Request) {
	owner, ok := ownerOrFail(w, r)
	if !ok {
		return
	}
	var req UpdateRatingsRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	ratings, changeSeq, err := s.svc.UpdateRatings(r.Context(), owner, r.PathValue("id"), req.Ratings)
	if err != nil {
		s.writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, RatingsResponse{
		Ratings:    ratings,
		ChangeSeq:  changeSeq,
		ServerTime: s.svc.ServerTime(),
	})
}

func (s *Server) handleFinishRun(w http.ResponseWriter, r *http.Request) {
	owner, ok := ownerOrFail(w, r)
	if !ok {
		return
	}
	var req FinishRunRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	run, didComplete, err := s.svc.FinishRun(r.Context(), owner, service.FinishRunInput{
		RunID:       r.PathValue("id"),
		CompletedAt: req.CompletedAt,
		Summary:     req.Summary,
	})
	if err != nil {
		s.writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, FinishRunResponse{
		Run:         run,
		DidComplete: didComplete,
		ServerTime:  s.svc.ServerTime(),
	})
}

func (s *Server) handleCreateShareLink(w http.ResponseWriter, r *http.Request) {
	owner, ok := ownerOrFail(w, r)
	if !ok {
		return
	}
	rotate := false
	if r.URL.Query().Has("rotate") {
		switch r.URL.Query().Get("rotate") {
		case "true":
			rotate = true
		case "false", "":
			rotate = false
		default:
			writeError(w, http.StatusBadRequest, "invalid_input", "rotate must be true or false")
			return
		}
	}
	runID := r.PathValue("id")
	var (
		token string
		err   error
	)
	if rotate {
		token, err = s.svc.RotateShareLink(r.Context(), owner, runID)
	} else {
		token, err = s.svc.CreateShareLink(r.Context(), owner, runID)
	}
	if err != nil {
		s.writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, ShareLinkResponse{
		RunID:      runID,
		ShareToken: token,
		ServerTime: s.svc.ServerTime(),
	})
}

func (s *Server) handleRotateShareLink(w http.ResponseWriter, r *http.Request) {
	owner, ok := ownerOrFail(w, r)
	if !ok {
		return
	}
	runID := r.PathValue("id")
	token, err := s.svc.RotateShareLink(r.Context(), owner, runID)
	if err != nil {
		s.writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, ShareLinkResponse{
		RunID:      runID,
		ShareToken: token,
		ServerTime: s.svc.ServerTime(),
	})
}

func (s *Server) handleCreateRunRealtimeGrant(w http.ResponseWriter, r *http.Request) {
	owner, ok := ownerOrFail(w, r)
	if !ok {
		return
	}
	grant, err := s.svc.CreateRunRealtimeGrant(r.Context(), owner, r.PathValue("id"))
	if err != nil {
		s.writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, RealtimeGrantResponse{
		Channel:    grant.Channel,
		Token:      grant.Token,
		ExpiresAt:  grant.ExpiresAt,
		ServerTime: s.svc.ServerTime(),
	})
}

func (s *Server) handleCreateSharedRunRealtimeGrant(w http.ResponseWriter, r *http.Request) {
	grant, err := s.svc.CreateSharedRunRealtimeGrant(r.Context(), r.PathValue("token"))
	if err != nil {
		s.writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, RealtimeGrantResponse{
		Channel:    grant.Channel,
		Token:      grant.Token,
		ExpiresAt:  grant.ExpiresAt,
		ServerTime: s.svc.ServerTime(),
	})
}

func (s *Server) handleDeleteRun(w http.ResponseWriter, r *http.Request) {
	owner, ok := ownerOrFail(w, r)
	if !ok {
		return
	}
	if err := s.svc.DeleteRun(r.Context(), owner, r.PathValue("id")); err != nil {
		s.writeDomainError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
