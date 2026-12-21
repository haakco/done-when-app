package api

import (
	"net/http"

	"github.com/haakco/done-when-app/server/internal/auth"
)

func (s *Server) handleMintOwnerLink(w http.ResponseWriter, _ *http.Request) {
	token, err := s.svc.MintOwnerLink()
	if err != nil {
		s.writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, OwnerLinkResponse{
		OwnerToken: token,
		ServerTime: s.svc.ServerTime(),
	})
}

func (s *Server) handleClaimOwnerLink(w http.ResponseWriter, r *http.Request) {
	accountOwner, ok := ownerOrFail(w, r)
	if !ok {
		return
	}
	rawOwnerToken := r.Header.Get(auth.OwnerTokenHeader)
	if rawOwnerToken == "" {
		writeError(w, http.StatusBadRequest, "missing_owner_token", auth.OwnerTokenHeader+" header is required")
		return
	}
	result, err := s.svc.ClaimOwnerLink(r.Context(), rawOwnerToken, accountOwner)
	if err != nil {
		s.writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, ClaimOwnerLinkResponse{
		Result:     result,
		ServerTime: s.svc.ServerTime(),
	})
}
