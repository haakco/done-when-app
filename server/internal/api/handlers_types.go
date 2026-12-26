package api

import (
	"fmt"
	"net/http"
	"strings"

	"github.com/haakco/done-when-app/server/internal/service"
	"github.com/haakco/done-when-app/server/internal/store"
)

func (s *Server) handleGetLibrary(w http.ResponseWriter, r *http.Request) {
	owner, ok := ownerOrFail(w, r)
	if !ok {
		return
	}
	page, err := parsePageParams(r)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_input", "limit must be between 1 and 200 and offset must be non-negative")
		return
	}
	view, err := s.svc.GetLibrary(r.Context(), owner, page)
	if err != nil {
		s.writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, view)
}

func (s *Server) handleListMeetingTypes(w http.ResponseWriter, r *http.Request) {
	owner, ok := ownerOrFail(w, r)
	if !ok {
		return
	}
	page, err := parsePageParams(r)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_input", "limit must be between 1 and 200 and offset must be non-negative")
		return
	}
	types, err := s.svc.ListMeetingTypes(r.Context(), owner, page)
	if err != nil {
		s.writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, MeetingTypeListResponse{
		Types:      types,
		Limit:      page.Limit,
		Offset:     page.Offset,
		ServerTime: s.svc.ServerTime(),
	})
}

func (s *Server) handleGetMeetingType(w http.ResponseWriter, r *http.Request) {
	owner, ok := ownerOrFail(w, r)
	if !ok {
		return
	}
	mt, err := s.svc.GetMeetingType(r.Context(), owner, r.PathValue("id"))
	if err != nil {
		s.writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, MeetingTypeResponse{
		Type:       mt,
		ServerTime: s.svc.ServerTime(),
	})
}

func (s *Server) handleSaveMeetingType(w http.ResponseWriter, r *http.Request) {
	owner, ok := ownerOrFail(w, r)
	if !ok {
		return
	}
	var req SaveMeetingTypeRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	if req.ExpectedVersion != nil && *req.ExpectedVersion < 0 {
		writeError(w, http.StatusBadRequest, "invalid_input", "expectedVersion must be non-negative")
		return
	}
	if req.ExpectedUpdatedAt != nil && req.ExpectedUpdatedAt.IsZero() {
		writeError(w, http.StatusBadRequest, "invalid_input", "expectedUpdatedAt must be a valid RFC3339 timestamp")
		return
	}
	ctx := r.Context()
	if req.ExpectedVersion != nil || req.ExpectedUpdatedAt != nil {
		ctx = store.WithSaveMeetingTypeCondition(ctx, store.SaveMeetingTypeCondition{
			ExpectedVersion:   req.ExpectedVersion,
			ExpectedUpdatedAt: req.ExpectedUpdatedAt,
		})
	}
	mt, err := s.svc.SaveMeetingType(ctx, owner, service.SaveMeetingTypeInput{
		ID:          r.PathValue("id"),
		Title:       req.Title,
		YAMLContent: req.YAMLContent,
	})
	if err != nil {
		s.writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, MeetingTypeResponse{
		Type:       mt,
		ServerTime: s.svc.ServerTime(),
	})
}

func (s *Server) handleImportMeetingTypes(w http.ResponseWriter, r *http.Request) {
	owner, ok := ownerOrFail(w, r)
	if !ok {
		return
	}
	var req ImportMeetingTypesRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	inputs := make([]service.SaveMeetingTypeInput, len(req.Items))
	for i, item := range req.Items {
		inputs[i] = service.SaveMeetingTypeInput{
			ID:          item.ID,
			Title:       item.Title,
			YAMLContent: item.YAMLContent,
		}
	}
	saved, err := s.svc.ImportMeetingTypes(r.Context(), owner, inputs)
	if err != nil {
		s.writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, ImportMeetingTypesResponse{
		Types:      saved,
		ServerTime: s.svc.ServerTime(),
	})
}

func (s *Server) handleDeleteMeetingType(w http.ResponseWriter, r *http.Request) {
	owner, ok := ownerOrFail(w, r)
	if !ok {
		return
	}
	if err := s.svc.DeleteMeetingType(r.Context(), owner, r.PathValue("id")); err != nil {
		s.writeDomainError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleExportMeetingType(w http.ResponseWriter, r *http.Request) {
	owner, ok := ownerOrFail(w, r)
	if !ok {
		return
	}
	mt, err := s.svc.GetMeetingType(r.Context(), owner, r.PathValue("id"))
	if err != nil {
		s.writeDomainError(w, err)
		return
	}
	filename := sanitizeFilename(mt.ID) + ".yaml"
	w.Header().Set("Content-Type", "text/yaml; charset=utf-8")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, filename))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(mt.YAMLContent))
}

func sanitizeFilename(raw string) string {
	var b strings.Builder
	for _, r := range raw {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			b.WriteRune(r)
		}
	}
	if b.Len() == 0 {
		return "meeting-type"
	}
	return b.String()
}
