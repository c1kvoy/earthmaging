package handler

import (
	"errors"
	"net/http"
	"time"

	"earthimaging/internal/domain"
)

func (h *Handler) handleTest(w http.ResponseWriter, r *http.Request) {
	msg, err := h.test.Hello(r.Context())
	if err != nil {
		h.internalError(w, r, err)
		return
	}
	// ЛР1: тело ответа — ровно "Hello!" (единственный не-JSON эндпоинт кроме /metrics)
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Write([]byte(msg)) //nolint:errcheck
}

type dbTestRequest struct {
	Value string `json:"value"`
}

func (h *Handler) handleDBTest(w http.ResponseWriter, r *http.Request) {
	var req dbTestRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	id, err := h.test.SaveRecord(r.Context(), req.Value)
	if err != nil {
		h.serviceError(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]int64{"id": id})
}

type credentialsRequest struct {
	Login    string `json:"login"`
	Password string `json:"password"`
}

func (h *Handler) handleRegister(w http.ResponseWriter, r *http.Request) {
	var req credentialsRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	id, err := h.auth.Register(r.Context(), req.Login, req.Password)
	if err != nil {
		h.serviceError(w, r, err)
		return
	}
	h.log.InfoContext(r.Context(), "user registered", "user_id", id, "login", req.Login)
	writeJSON(w, http.StatusCreated, map[string]int64{"id": id})
}

func (h *Handler) handleLogin(w http.ResponseWriter, r *http.Request) {
	var req credentialsRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	token, userID, err := h.auth.Login(r.Context(), req.Login, req.Password)
	if err != nil {
		if errors.Is(err, domain.ErrInvalidCredentials) {
			h.log.WarnContext(r.Context(), "login failed", "login", req.Login)
		}
		h.serviceError(w, r, err)
		return
	}
	h.log.InfoContext(r.Context(), "user logged in", "user_id", userID, "login", req.Login)
	writeJSON(w, http.StatusOK, map[string]string{"token": token})
}

type createImageRequest struct {
	AreaName    string   `json:"area_name"`
	Lat         *float64 `json:"lat"`
	Lon         *float64 `json:"lon"`
	ResolutionM *float64 `json:"resolution_m"`
}

type createImageResponse struct {
	ID     int64  `json:"id"`
	Status string `json:"status"`
}

func (h *Handler) handleCreateImage(w http.ResponseWriter, r *http.Request) {
	userID, ok := UserIDFromContext(r.Context())
	if !ok {
		writeError(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	var req createImageRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	o, err := h.orders.Create(r.Context(), userID, domain.NewOrder{
		AreaName:    req.AreaName,
		Lat:         req.Lat,
		Lon:         req.Lon,
		ResolutionM: req.ResolutionM,
	})
	if err != nil {
		h.serviceError(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, createImageResponse{ID: o.ID, Status: string(o.Status)})
}

type imageResponse struct {
	ID          int64     `json:"id"`
	AreaName    string    `json:"area_name"`
	Lat         float64   `json:"lat"`
	Lon         float64   `json:"lon"`
	ResolutionM float64   `json:"resolution_m"`
	Status      string    `json:"status"`
	ImageURL    *string   `json:"image_url"`
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`
}

func (h *Handler) handleListImages(w http.ResponseWriter, r *http.Request) {
	userID, ok := UserIDFromContext(r.Context())
	if !ok {
		writeError(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	orders, err := h.orders.List(r.Context(), userID)
	if err != nil {
		h.internalError(w, r, err)
		return
	}
	resp := make([]imageResponse, len(orders))
	for i, o := range orders {
		resp[i] = imageResponse{
			ID: o.ID, AreaName: o.AreaName, Lat: o.Lat, Lon: o.Lon,
			ResolutionM: o.ResolutionM, Status: string(o.Status), ImageURL: o.ImageURL,
			CreatedAt: o.CreatedAt, UpdatedAt: o.UpdatedAt,
		}
	}
	writeJSON(w, http.StatusOK, resp)
}

func (h *Handler) serviceError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case domain.IsValidation(err):
		writeError(w, http.StatusBadRequest, err.Error())
	case errors.Is(err, domain.ErrLoginTaken):
		writeError(w, http.StatusConflict, err.Error())
	case errors.Is(err, domain.ErrInvalidCredentials), errors.Is(err, domain.ErrUnauthorized):
		writeError(w, http.StatusUnauthorized, err.Error())
	case errors.Is(err, domain.ErrNotFound):
		writeError(w, http.StatusNotFound, err.Error())
	default:
		h.internalError(w, r, err)
	}
}

func (h *Handler) internalError(w http.ResponseWriter, r *http.Request, err error) {
	h.log.ErrorContext(r.Context(), "internal error", "error", err)
	writeError(w, http.StatusInternalServerError, "internal error")
}
