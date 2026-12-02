package server

import (
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"os"
	"strings"

	"github.com/k7airos/jinx-agent/internal/config"
	"github.com/k7airos/jinx-agent/internal/runtime"
)

const maxBodyBytes = 1 << 20

type Server struct {
	engine *runtime.Engine
	mux    *http.ServeMux
}

func New(engine *runtime.Engine) *Server {
	s := &Server{engine: engine, mux: http.NewServeMux()}
	s.mux.HandleFunc("/health", s.handleHealth)
	s.mux.HandleFunc("/v1/catalog", s.withAuth(s.handleCatalog))
	s.mux.HandleFunc("/v1/execute", s.withAuth(s.handleExecute))
	return s
}

func (s *Server) Handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		s.mux.ServeHTTP(w, r)
	})
}

func (s *Server) withAuth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		envName := s.engine.Config().Server.AuthTokenEnv
		if envName != "" {
			expected := strings.TrimSpace(os.Getenv(envName))
			if expected != "" {
				got := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
				if got == r.Header.Get("Authorization") || subtle.ConstantTimeCompare([]byte(got), []byte(expected)) != 1 {
					writeError(w, http.StatusUnauthorized, "unauthorized", "invalid bearer token")
					return
				}
			}
		}
		next(w, r)
	}
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		writeError(w, http.StatusMethodNotAllowed, "method_not_allowed", "GET required")
		return
	}
	mem := s.engine.Memory()
	memHealthy := true
	if mem.Enabled() {
		memHealthy = mem.Health(r.Context()) == nil
	}
	toolList := s.engine.Tools().Catalog()
	toolIDs := make([]string, 0, len(toolList))
	for _, t := range toolList {
		toolIDs = append(toolIDs, t.ID)
	}
	_ = json.NewEncoder(w).Encode(map[string]any{
		"status":          "ok",
		"protocolVersion": 1,
		"readOnly":        true,
		"tools":           toolIDs,
		"skillsCount":     s.engine.Skills().Count(),
		"memory": map[string]any{
			"provider": mem.Name(),
			"enabled":  mem.Enabled(),
			"healthy":  memHealthy,
		},
	})
}

func (s *Server) handleCatalog(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		writeError(w, http.StatusMethodNotAllowed, "method_not_allowed", "GET required")
		return
	}
	models := s.engine.Config().LLM.Models
	if models == nil {
		models = []config.ModelSpec{}
	}
	_ = json.NewEncoder(w).Encode(map[string]any{
		"protocolVersion": 1,
		"readOnly":        true,
		"models":          models,
		"skills":          s.engine.Skills().Catalog(),
		"tools":           s.engine.Tools().Catalog(),
		"memoryProvider":  s.engine.Memory().Name(),
	})
}

func (s *Server) handleExecute(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		writeError(w, http.StatusMethodNotAllowed, "method_not_allowed", "POST required")
		return
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, maxBodyBytes+1))
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "unreadable body")
		return
	}
	if len(raw) > maxBodyBytes {
		writeError(w, http.StatusRequestEntityTooLarge, "too_large", "request exceeds 1 MiB")
		return
	}
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.DisallowUnknownFields()
	var req runtime.ExecuteRequest
	if err := dec.Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "validation", "invalid execute request")
		return
	}
	if err := dec.Decode(new(any)); !errors.Is(err, io.EOF) {
		writeError(w, http.StatusBadRequest, "validation", "trailing JSON")
		return
	}
	resp, err := s.engine.Execute(r.Context(), req)
	if err != nil {
		log.Printf("execute trace=%s failed: %v", req.TraceID, err)
		writeError(w, http.StatusBadGateway, "execution_failed", "agent execution failed")
		return
	}
	_ = json.NewEncoder(w).Encode(resp)
}

func writeError(w http.ResponseWriter, status int, code, message string) {
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"error": map[string]string{
			"code":    code,
			"message": message,
		},
	})
}
