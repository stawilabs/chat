package main

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/pitabwire/frame/v3/security"
	"github.com/stretchr/testify/require"
)

func TestForShardKeepsTheQueueURIsEncoding(t *testing.T) {
	uri := "nats://nats:4222?subject=svc.chat.gateway.delivery.queue&stream_subjects=svc.chat.gateway.%3E"
	require.Equal(t, uri, forShard(uri, 0))
	require.Equal(t, "gateway.event.delivery.2", forShard("gateway.event.delivery.%d", 2))
}

type oneToken string

func (o oneToken) Authenticate(ctx context.Context, token string, _ ...security.AuthOption) (context.Context, error) {
	if token != string(o) {
		return nil, errors.New("unknown token")
	}
	return ctx, nil
}

func TestBearerAuthorizer(t *testing.T) {
	authorize := bearerAuthorizer(oneToken("good"))
	for header, ok := range map[string]bool{"Bearer good": true, "Bearer bad": false, "Basic good": false, "": false} {
		r := httptest.NewRequest(http.MethodGet, "/", http.NoBody)
		r.Header.Set("Authorization", header)
		require.Equal(t, ok, authorize(r) == nil, "Authorization: %q", header)
	}
}
