package web

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"xui-recharge/internal/config"
	"xui-recharge/internal/database"
	"xui-recharge/internal/panel"
	"xui-recharge/internal/service"
)

func TestStaticPagesHealthAndAdminCSRF(t *testing.T) {
	db, err := database.Open(filepath.Join(t.TempDir(), "recharge.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	cfg := config.Config{
		Server:   config.ServerConfig{Host: "127.0.0.1", Port: 8080, Timezone: "Asia/Shanghai"},
		Database: config.DatabaseConfig{Path: filepath.Join(t.TempDir(), "recharge.db")},
		Panel:    config.PanelConfig{Mode: "mock", TimeoutSeconds: 5, TLSVerify: true},
		Recharge: config.RechargeConfig{AllowExpiredRenewal: true, MaxDaysPerOrder: 3650, MaxTrafficGBPerOrder: 10000},
		Security: config.SecurityConfig{MaxFailedAttempts: 5, AdminSessionHours: 12, CardHMACSecret: []byte(strings.Repeat("c", 64)), SessionSecret: []byte(strings.Repeat("s", 64)), AdminUsername: "admin", AdminInitialPassword: "valid-test-admin-password"},
	}
	app := service.New(db, panel.NewMock(), cfg)
	if err := app.EnsureInitialAdmin(context.Background()); err != nil {
		t.Fatal(err)
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	router := NewRouter(app, cfg, logger)
	for _, target := range []string{"/", "/admin", "/assets/css/app.css", "/assets/js/user.js"} {
		request := httptest.NewRequest(http.MethodGet, target, nil)
		response := httptest.NewRecorder()
		router.ServeHTTP(response, request)
		if response.Code != http.StatusOK {
			t.Fatalf("GET %s status = %d", target, response.Code)
		}
	}
	health := httptest.NewRecorder()
	router.ServeHTTP(health, httptest.NewRequest(http.MethodGet, "/api/healthz", nil))
	if health.Code != http.StatusOK || !strings.Contains(health.Body.String(), `"status":"ok"`) {
		t.Fatalf("health response = %d %s", health.Code, health.Body.String())
	}
	unauthorized := httptest.NewRecorder()
	router.ServeHTTP(unauthorized, httptest.NewRequest(http.MethodGet, "/api/admin/dashboard", nil))
	if unauthorized.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated admin API returned %d", unauthorized.Code)
	}
	unauthorized = httptest.NewRecorder()
	router.ServeHTTP(unauthorized, httptest.NewRequest(http.MethodGet, "/api/admin/traffic-report", nil))
	if unauthorized.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated traffic report returned %d", unauthorized.Code)
	}
	unauthorized = httptest.NewRecorder()
	router.ServeHTTP(unauthorized, httptest.NewRequest(http.MethodGet, "/api/admin/client-reset-plans", nil))
	if unauthorized.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated plan management returned %d", unauthorized.Code)
	}

	loginBody := []byte(`{"username":"admin","password":"valid-test-admin-password"}`)
	loginRequest := httptest.NewRequest(http.MethodPost, "/api/admin/auth/login", bytes.NewReader(loginBody))
	loginRequest.Header.Set("Content-Type", "application/json")
	loginResponse := httptest.NewRecorder()
	router.ServeHTTP(loginResponse, loginRequest)
	if loginResponse.Code != http.StatusOK {
		t.Fatalf("login failed: %d %s", loginResponse.Code, loginResponse.Body.String())
	}
	var decoded struct {
		Data struct {
			CSRFToken string `json:"csrfToken"`
		} `json:"data"`
	}
	if err := json.Unmarshal(loginResponse.Body.Bytes(), &decoded); err != nil {
		t.Fatal(err)
	}
	var sessionCookie, csrfCookie *http.Cookie
	for _, cookie := range loginResponse.Result().Cookies() {
		if cookie.Name == "admin_session" {
			sessionCookie = cookie
		}
		if cookie.Name == "admin_csrf" {
			csrfCookie = cookie
		}
	}
	if sessionCookie == nil || csrfCookie == nil || decoded.Data.CSRFToken == "" {
		t.Fatal("login did not establish session and CSRF cookies")
	}

	postPanelTest := func(csrf string) *httptest.ResponseRecorder {
		body := []byte(`{}`)
		request := httptest.NewRequest(http.MethodPost, "/api/admin/panel/test", bytes.NewReader(body))
		request.Header.Set("Content-Type", "application/json")
		request.AddCookie(sessionCookie)
		request.AddCookie(csrfCookie)
		if csrf != "" {
			request.Header.Set("X-CSRF-Token", csrf)
		}
		response := httptest.NewRecorder()
		router.ServeHTTP(response, request)
		return response
	}
	if response := postPanelTest(""); response.Code != http.StatusForbidden {
		t.Fatalf("missing CSRF header returned %d", response.Code)
	}
	if response := postPanelTest(decoded.Data.CSRFToken); response.Code != http.StatusOK {
		t.Fatalf("valid admin request returned %d: %s", response.Code, response.Body.String())
	}
	planPayload := []byte(`{"name":"测试套餐","trafficGB":0.5,"pointsCost":3,"durationMonths":2,"enabled":true,"sortOrder":1}`)
	postPlan := func(csrf string) *httptest.ResponseRecorder {
		request := httptest.NewRequest(http.MethodPost, "/api/admin/client-reset-plans", bytes.NewReader(planPayload))
		request.Header.Set("Content-Type", "application/json")
		request.AddCookie(sessionCookie)
		request.AddCookie(csrfCookie)
		if csrf != "" {
			request.Header.Set("X-CSRF-Token", csrf)
		}
		response := httptest.NewRecorder()
		router.ServeHTTP(response, request)
		return response
	}
	if response := postPlan(""); response.Code != http.StatusForbidden {
		t.Fatalf("plan creation without CSRF returned %d", response.Code)
	}
	createdResponse := postPlan(decoded.Data.CSRFToken)
	if createdResponse.Code != http.StatusOK {
		t.Fatalf("plan creation returned %d: %s", createdResponse.Code, createdResponse.Body.String())
	}
	var created struct {
		Data struct {
			Code         string `json:"code"`
			Version      int64  `json:"version"`
			TrafficBytes int64  `json:"trafficBytes"`
		} `json:"data"`
	}
	if err := json.Unmarshal(createdResponse.Body.Bytes(), &created); err != nil || created.Data.Code == "" || created.Data.Version != 1 || created.Data.TrafficBytes != 536870912 {
		t.Fatalf("plan response = %#v, %v", created, err)
	}
	publicResponse := httptest.NewRecorder()
	router.ServeHTTP(publicResponse, httptest.NewRequest(http.MethodGet, "/api/public/client-reset/plans", nil))
	if publicResponse.Code != http.StatusOK || !strings.Contains(publicResponse.Body.String(), created.Data.Code) {
		t.Fatalf("public plans = %d %s", publicResponse.Code, publicResponse.Body.String())
	}
	disablePayload := []byte(`{"name":"测试套餐","trafficGB":0.5,"pointsCost":3,"durationMonths":2,"enabled":false,"sortOrder":1,"version":1}`)
	disable := httptest.NewRequest(http.MethodPut, "/api/admin/client-reset-plans/"+created.Data.Code, bytes.NewReader(disablePayload))
	disable.Header.Set("Content-Type", "application/json")
	disable.Header.Set("X-CSRF-Token", decoded.Data.CSRFToken)
	disable.AddCookie(sessionCookie)
	disable.AddCookie(csrfCookie)
	disableResponse := httptest.NewRecorder()
	router.ServeHTTP(disableResponse, disable)
	if disableResponse.Code != http.StatusOK {
		t.Fatalf("disable plan = %d %s", disableResponse.Code, disableResponse.Body.String())
	}
	publicResponse = httptest.NewRecorder()
	router.ServeHTTP(publicResponse, httptest.NewRequest(http.MethodGet, "/api/public/client-reset/plans", nil))
	if strings.Contains(publicResponse.Body.String(), created.Data.Code) {
		t.Fatalf("disabled plan exposed publicly: %s", publicResponse.Body.String())
	}
	if _, err := db.Exec(`UPDATE client_reset_plans SET enabled=0`); err != nil {
		t.Fatal(err)
	}
	publicResponse = httptest.NewRecorder()
	router.ServeHTTP(publicResponse, httptest.NewRequest(http.MethodGet, "/api/public/client-reset/plans", nil))
	if publicResponse.Code != http.StatusOK || !strings.Contains(publicResponse.Body.String(), `"items":[]`) {
		t.Fatalf("empty enabled plans = %d %s", publicResponse.Code, publicResponse.Body.String())
	}
	for _, tc := range []struct {
		path string
		want int
	}{{"/api/admin/traffic-report", 200}, {"/api/admin/traffic-report?start=2026-02-30", 400}, {"/api/admin/traffic-report?start=2026-12-09&end=2026-12-08", 400}} {
		request := httptest.NewRequest(http.MethodGet, tc.path, nil)
		request.AddCookie(sessionCookie)
		response := httptest.NewRecorder()
		router.ServeHTTP(response, request)
		if response.Code != tc.want {
			t.Fatalf("GET %s returned %d, want %d: %s", tc.path, response.Code, tc.want, response.Body.String())
		}
	}
}
