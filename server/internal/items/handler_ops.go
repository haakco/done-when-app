package items

import "net/http"

func (h *Handler) handleListMeasurements(w http.ResponseWriter, r *http.Request) {
	access, ok := h.requireAccess(w, r, false)
	if !ok {
		return
	}
	q := r.URL.Query()
	res, err := h.svc.Store().ListMeasurements(r.Context(), access.ItemID, q.Get("run"), q.Get("after"), parseLimitQuery(r))
	if err != nil {
		h.writeErr(w, r, err)
		return
	}
	writeJSONResponse(w, http.StatusOK, res)
}

func (h *Handler) handleAddMeasurements(w http.ResponseWriter, r *http.Request) {
	access, ok := h.requireAccess(w, r, true)
	if !ok {
		return
	}
	var req MeasurementBulkRequest
	if !decodeJSONBody(w, r, &req) {
		return
	}
	res, err := h.svc.AddMeasurements(r.Context(), access, req.Rows)
	if err != nil {
		h.writeErr(w, r, err)
		return
	}
	writeJSONResponse(w, http.StatusOK, res)
}

func (h *Handler) handleAddMeasurementsCSV(w http.ResponseWriter, r *http.Request) {
	access, ok := h.requireAccess(w, r, true)
	if !ok {
		return
	}
	var req MeasurementCSVRequest
	if !decodeJSONBody(w, r, &req) {
		return
	}
	res, err := h.svc.AddMeasurementsCSV(r.Context(), access, req.CSV)
	if err != nil {
		h.writeErr(w, r, err)
		return
	}
	writeJSONResponse(w, http.StatusOK, res)
}

func (h *Handler) handleListRuns(w http.ResponseWriter, r *http.Request) {
	access, ok := h.requireAccess(w, r, false)
	if !ok {
		return
	}
	res, err := h.svc.Store().ListRuns(r.Context(), access.ItemID, r.URL.Query().Get("after"), parseLimitQuery(r))
	if err != nil {
		h.writeErr(w, r, err)
		return
	}
	writeJSONResponse(w, http.StatusOK, res)
}

func (h *Handler) handleCreateRun(w http.ResponseWriter, r *http.Request) {
	access, ok := h.requireAccess(w, r, true)
	if !ok {
		return
	}
	var req CreateRunRequest
	if !decodeJSONBody(w, r, &req) {
		return
	}
	if _, err := h.svc.Store().CreateRun(r.Context(), access.ItemID, req, h.svc.Now()); err != nil {
		h.writeErr(w, r, err)
		return
	}
	read, _, err := h.svc.ReadItem(r.Context(), access)
	if err != nil {
		h.writeErr(w, r, err)
		return
	}
	writeJSONResponse(w, http.StatusCreated, read)
}

func (h *Handler) handleCreateEstimate(w http.ResponseWriter, r *http.Request) {
	access, ok := h.requireAccess(w, r, true)
	if !ok {
		return
	}
	var req CreateEstimateRequest
	if !decodeJSONBody(w, r, &req) {
		return
	}
	res, err := h.svc.Store().CreateEstimate(r.Context(), access.ItemID, req, h.svc.Now())
	if err != nil {
		h.writeErr(w, r, err)
		return
	}
	writeJSONResponse(w, http.StatusCreated, res)
}

func (h *Handler) handleCompleteProject(w http.ResponseWriter, r *http.Request) {
	access, ok := h.requireAccess(w, r, true)
	if !ok {
		return
	}
	var req CompleteProjectRequest
	if !decodeJSONBody(w, r, &req) {
		return
	}
	t, err := parseTimeRFC3339(req.CompletedAt)
	if err != nil {
		h.writeErr(w, r, newProblem(400, CodeInvalid, "Invalid completedAt", err.Error()))
		return
	}
	if err := h.svc.Store().SetProjectStatus(r.Context(), access.ItemID, "completed", &t, h.svc.Now()); err != nil {
		h.writeErr(w, r, err)
		return
	}
	read, _, err := h.svc.ReadItem(r.Context(), access)
	if err != nil {
		h.writeErr(w, r, err)
		return
	}
	writeJSONResponse(w, http.StatusOK, read)
}

func (h *Handler) handleCancelProject(w http.ResponseWriter, r *http.Request) {
	h.setProjectLifecycle(w, r, "canceled")
}

func (h *Handler) handleReopenProject(w http.ResponseWriter, r *http.Request) {
	h.setProjectLifecycle(w, r, "active")
}

func (h *Handler) setProjectLifecycle(w http.ResponseWriter, r *http.Request, status string) {
	access, ok := h.requireAccess(w, r, true)
	if !ok {
		return
	}
	if err := h.svc.Store().SetProjectStatus(r.Context(), access.ItemID, status, nil, h.svc.Now()); err != nil {
		h.writeErr(w, r, err)
		return
	}
	read, _, err := h.svc.ReadItem(r.Context(), access)
	if err != nil {
		h.writeErr(w, r, err)
		return
	}
	writeJSONResponse(w, http.StatusOK, read)
}

func (h *Handler) handleRunForecast(w http.ResponseWriter, r *http.Request) {
	access, ok := h.requireAccess(w, r, true)
	if !ok {
		return
	}
	var req RunForecastRequest
	if r.Body != nil && r.ContentLength != 0 {
		if !decodeJSONBody(w, r, &req) {
			return
		}
	}
	res, err := h.svc.RunForecast(r.Context(), access, req)
	if err != nil {
		h.writeErr(w, r, err)
		return
	}
	writeJSONResponse(w, http.StatusCreated, res)
}

func (h *Handler) handleLatestForecast(w http.ResponseWriter, r *http.Request) {
	access, ok := h.requireAccess(w, r, false)
	if !ok {
		return
	}
	res, err := h.svc.Store().GetLatestForecastRun(r.Context(), access.ItemID)
	if err != nil {
		h.writeErr(w, r, err)
		return
	}
	writeConditionalJSON(w, r, computeETag(res), res)
}

func (h *Handler) handleGetForecastRun(w http.ResponseWriter, r *http.Request) {
	access, ok := h.requireAccess(w, r, false)
	if !ok {
		return
	}
	res, err := h.svc.Store().GetForecastRunByUUID(r.Context(), access.ItemID, r.PathValue("runUuid"))
	if err != nil {
		h.writeErr(w, r, err)
		return
	}
	writeConditionalJSON(w, r, computeETag(res), res)
}

func (h *Handler) handleForecastStory(w http.ResponseWriter, r *http.Request) {
	access, ok := h.requireAccess(w, r, false)
	if !ok {
		return
	}
	res, err := h.svc.Store().BuildForecastStory(r.Context(), access.ItemID, h.svc.Now())
	if err != nil {
		h.writeErr(w, r, err)
		return
	}
	writeConditionalJSON(w, r, computeETag(res), res)
}

func (h *Handler) handleUpdatePlan(w http.ResponseWriter, r *http.Request) {
	access, ok := h.requireAccess(w, r, true)
	if !ok {
		return
	}
	var req PlanUpdateRequest
	if !decodeJSONBody(w, r, &req) {
		return
	}
	if err := h.svc.Store().UpdatePlan(r.Context(), access.ItemID, req, h.svc.Now()); err != nil {
		h.writeErr(w, r, err)
		return
	}
	read, _, err := h.svc.ReadItem(r.Context(), access)
	if err != nil {
		h.writeErr(w, r, err)
		return
	}
	writeJSONResponse(w, http.StatusOK, read)
}

func (h *Handler) handlePlanForecast(w http.ResponseWriter, r *http.Request) {
	access, ok := h.requireAccess(w, r, false)
	if !ok {
		return
	}
	res, err := h.svc.Store().ComputeAndStorePlanForecast(r.Context(), access.ItemID, h.svc.Now())
	if err != nil {
		h.writeErr(w, r, err)
		return
	}
	writeJSONResponse(w, http.StatusOK, res)
}

func (h *Handler) handleAddModelVersion(w http.ResponseWriter, r *http.Request) {
	access, ok := h.requireAccess(w, r, true)
	if !ok {
		return
	}
	var req ModelVersionCreateRequest
	if !decodeJSONBody(w, r, &req) {
		return
	}
	if _, err := h.svc.Store().AddModelVersion(r.Context(), access.ItemID, req, h.svc.Now()); err != nil {
		h.writeErr(w, r, err)
		return
	}
	read, _, err := h.svc.ReadItem(r.Context(), access)
	if err != nil {
		h.writeErr(w, r, err)
		return
	}
	writeJSONResponse(w, http.StatusCreated, read)
}

func (h *Handler) handleCopyModel(w http.ResponseWriter, r *http.Request) {
	access, ok := h.requireAccess(w, r, false)
	if !ok {
		return
	}
	var req ModelCopyRequest
	if r.Body != nil && r.ContentLength != 0 {
		if !decodeJSONBody(w, r, &req) {
			return
		}
	}
	res, err := h.svc.CopyModel(r.Context(), access, req)
	if err != nil {
		h.writeErr(w, r, err)
		return
	}
	writeJSONResponse(w, http.StatusCreated, res)
}

func (h *Handler) handleRunModel(w http.ResponseWriter, r *http.Request) {
	access, ok := h.requireAccess(w, r, true)
	if !ok {
		return
	}
	var req ModelRunRequest
	if !decodeJSONBody(w, r, &req) {
		return
	}
	res, err := h.svc.RunModel(r.Context(), access, req)
	if err != nil {
		h.writeErr(w, r, err)
		return
	}
	writeJSONResponse(w, http.StatusCreated, res)
}

func (h *Handler) handleLatestModelRun(w http.ResponseWriter, r *http.Request) {
	access, ok := h.requireAccess(w, r, false)
	if !ok {
		return
	}
	res, err := h.svc.Store().GetLatestModelRun(r.Context(), access.ItemID)
	if err != nil {
		h.writeErr(w, r, err)
		return
	}
	writeConditionalJSON(w, r, computeETag(res), res)
}

func (h *Handler) handleGetModelRun(w http.ResponseWriter, r *http.Request) {
	access, ok := h.requireAccess(w, r, false)
	if !ok {
		return
	}
	res, err := h.svc.Store().GetModelRunByUUID(r.Context(), access.ItemID, r.PathValue("runUuid"))
	if err != nil {
		h.writeErr(w, r, err)
		return
	}
	writeConditionalJSON(w, r, computeETag(res), res)
}

func (h *Handler) handleCalculateModel(w http.ResponseWriter, r *http.Request) {
	access, ok := h.requireAccess(w, r, false)
	if !ok {
		return
	}
	var req ModelCalculateRequest
	if !decodeJSONBody(w, r, &req) {
		return
	}
	res, err := h.svc.CalculateModel(r.Context(), access, req)
	if err != nil {
		h.writeErr(w, r, err)
		return
	}
	writeJSONResponse(w, http.StatusOK, res)
}

func (h *Handler) handleGetAlerts(w http.ResponseWriter, r *http.Request) {
	access, ok := h.requireAccess(w, r, true)
	if !ok {
		return
	}
	principalID := ""
	if access.Account != nil {
		principalID = access.Account.PrincipalID
	}
	res, err := h.svc.Store().GetAlertSettings(r.Context(), access.ItemID, principalID)
	if err != nil {
		h.writeErr(w, r, err)
		return
	}
	writeJSONResponse(w, http.StatusOK, res)
}

func (h *Handler) handleListAlertDeliveries(w http.ResponseWriter, r *http.Request) {
	access, ok := h.requireAccess(w, r, true)
	if !ok {
		return
	}
	res, err := h.svc.Store().ListAlertDeliveries(r.Context(), access.ItemID)
	if err != nil {
		h.writeErr(w, r, err)
		return
	}
	writeJSONResponse(w, http.StatusOK, res)
}

func (h *Handler) handleAddAlertRule(w http.ResponseWriter, r *http.Request) {
	access, ok := h.requireAccess(w, r, true)
	if !ok {
		return
	}
	var req AlertRuleSpecDTO
	if !decodeJSONBody(w, r, &req) {
		return
	}
	res, err := h.svc.Store().AddAlertRule(r.Context(), access.ItemID, req, h.svc.Now())
	if err != nil {
		h.writeErr(w, r, err)
		return
	}
	writeJSONResponse(w, http.StatusCreated, res)
}

func (h *Handler) handleDeleteAlertRule(w http.ResponseWriter, r *http.Request) {
	access, ok := h.requireAccess(w, r, true)
	if !ok {
		return
	}
	if err := h.svc.Store().DeleteAlertRule(r.Context(), access.ItemID, r.PathValue("ruleUuid"), h.svc.Now()); err != nil {
		h.writeErr(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *Handler) handleAddAlertWebhook(w http.ResponseWriter, r *http.Request) {
	access, ok := h.requireAccess(w, r, true)
	if !ok {
		return
	}
	var req CreateWebhookRequest
	if !decodeJSONBody(w, r, &req) {
		return
	}
	res, err := h.svc.Store().AddAlertWebhook(r.Context(), access.ItemID, AlertDestWebhook, req.Endpoint, h.svc.Now())
	if err != nil {
		h.writeErr(w, r, err)
		return
	}
	writeJSONResponse(w, http.StatusCreated, res)
}

func (h *Handler) handleAddAlertSlack(w http.ResponseWriter, r *http.Request) {
	access, ok := h.requireAccess(w, r, true)
	if !ok {
		return
	}
	var req CreateSlackRequest
	if !decodeJSONBody(w, r, &req) {
		return
	}
	res, err := h.svc.Store().AddAlertWebhook(r.Context(), access.ItemID, AlertDestSlack, req.WebhookURL, h.svc.Now())
	if err != nil {
		h.writeErr(w, r, err)
		return
	}
	writeJSONResponse(w, http.StatusCreated, res.Webhook)
}

func (h *Handler) handleDeleteAlertWebhook(w http.ResponseWriter, r *http.Request) {
	access, ok := h.requireAccess(w, r, true)
	if !ok {
		return
	}
	if err := h.svc.Store().DeleteAlertWebhook(r.Context(), access.ItemID, r.PathValue("webhookUuid"), h.svc.Now()); err != nil {
		h.writeErr(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *Handler) handleSubscribeAlertEmail(w http.ResponseWriter, r *http.Request) {
	access, ok := h.requireAccess(w, r, true)
	if !ok {
		return
	}
	if access.Account == nil || access.Account.PrincipalID == "" {
		h.writeErr(w, r, newProblem(401, CodeSignInRequired, "Sign in required", "Sign in to subscribe to email alerts."))
		return
	}
	res, err := h.svc.Store().UpsertAlertSubscription(r.Context(), access.ItemID, *access.Account, h.svc.Now())
	if err != nil {
		h.writeErr(w, r, err)
		return
	}
	writeJSONResponse(w, http.StatusCreated, res)
}

func (h *Handler) handleUnsubscribeAlertEmail(w http.ResponseWriter, r *http.Request) {
	access, ok := h.requireAccess(w, r, true)
	if !ok {
		return
	}
	if access.Account == nil || access.Account.PrincipalID == "" {
		h.writeErr(w, r, newProblem(401, CodeSignInRequired, "Sign in required", "Sign in to unsubscribe from email alerts."))
		return
	}
	if err := h.svc.Store().DeleteAlertSubscription(r.Context(), access.ItemID, access.Account.PrincipalID, h.svc.Now()); err != nil {
		h.writeErr(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
