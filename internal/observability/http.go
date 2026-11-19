package observability

import (
	"context"
	"log/slog"
	"net/http"
	"time"
)

type requestIDKey struct{}

func WithRequestID(ctx context.Context, requestID string) context.Context {
	return context.WithValue(ctx, requestIDKey{}, requestID)
}

func RequestID(ctx context.Context) string {
	requestID, _ := ctx.Value(requestIDKey{}).(string)
	return requestID
}

func LogOutgoingRequest(ctx context.Context, provider string, request *http.Request, body string) time.Time {
	started := time.Now()
	slog.Info("outbound API request",
		"provider", provider,
		"request_id", RequestID(ctx),
		"method", request.Method,
		"url", request.URL.String(),
		"headers", request.Header,
		"body", body,
	)
	return started
}

func LogOutgoingResponse(ctx context.Context, provider string, request *http.Request, status int, headers http.Header, body string, started time.Time, readErr error) {
	attrs := []any{
		"provider", provider,
		"request_id", RequestID(ctx),
		"method", request.Method,
		"url", request.URL.String(),
		"status", status,
		"headers", headers,
		"body", body,
		"latency_ms", time.Since(started).Milliseconds(),
	}
	if readErr != nil {
		attrs = append(attrs, "read_error", readErr.Error())
	}
	slog.Info("outbound API response", attrs...)
}

func LogOutgoingError(ctx context.Context, provider string, request *http.Request, started time.Time, err error) {
	slog.Error("outbound API request failed",
		"provider", provider,
		"request_id", RequestID(ctx),
		"method", request.Method,
		"url", request.URL.String(),
		"headers", request.Header,
		"latency_ms", time.Since(started).Milliseconds(),
		"error", err,
	)
}
