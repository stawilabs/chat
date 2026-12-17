package handlers

import (
	"context"
	"testing"

	commonv1 "buf.build/gen/go/antinvestor/common/protocolbuffers/go/common/v1"
	chatv1 "buf.build/gen/go/stawi/chat/protocolbuffers/go/chat/v1"
	"connectrpc.com/connect/v2"
	"github.com/pitabwire/frame/v3/security"
	"github.com/stretchr/testify/require"
)

const testGatewayServiceName = "service_chat_gateway"

func relayTestCtx(profileID, contactID, serviceName string, roles ...string) context.Context {
	claims := &security.AuthenticationClaims{
		TenantID:    "tenant1",
		PartitionID: "partition1",
		ContactID:   contactID,
		ServiceName: serviceName,
		Roles:       roles,
	}
	claims.Subject = profileID
	return claims.ClaimsToContext(context.Background())
}

func TestLiveRequestSource_OnlyGatewayMayImpersonate(t *testing.T) {
	user := &commonv1.ContactLink{ProfileId: "user-profile", ContactId: "user-contact"}

	testCases := []struct {
		name        string
		ctx         context.Context
		source      *commonv1.ContactLink
		wantProfile string
		wantCode    connect.Code
	}{
		{
			name:        "gateway service principal acts for the named user",
			ctx:         relayTestCtx("gateway-sa", "", testGatewayServiceName, "internal"),
			source:      user,
			wantProfile: "user-profile",
		},
		{
			name:     "gateway must name a profile",
			ctx:      relayTestCtx("gateway-sa", "", testGatewayServiceName, "internal"),
			source:   &commonv1.ContactLink{ContactId: "user-contact"},
			wantCode: connect.CodePermissionDenied,
		},
		{
			name:        "other internal principal with a contact acts only as itself",
			ctx:         relayTestCtx("bot-profile", "bot-contact", "service_other", "internal"),
			source:      user,
			wantProfile: "bot-profile",
		},
		{
			name:        "internal principal without a service name acts only as itself",
			ctx:         relayTestCtx("bot-profile", "bot-contact", "", "internal"),
			source:      user,
			wantProfile: "bot-profile",
		},
		{
			name:     "gateway service name without the internal role cannot impersonate",
			ctx:      relayTestCtx("gateway-sa", "", testGatewayServiceName),
			source:   user,
			wantCode: connect.CodeUnauthenticated,
		},
		{
			name:        "a person acts as themselves whatever source they send",
			ctx:         relayTestCtx("person-profile", "person-contact", ""),
			source:      user,
			wantProfile: "person-profile",
		},
	}

	server := &ChatServer{GatewayServiceNames: []string{testGatewayServiceName}}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := server.liveRequestSource(tc.ctx, &chatv1.LiveRequest{Source: tc.source})
			if tc.wantCode != 0 {
				require.Error(t, err)
				require.Equal(t, tc.wantCode, connect.CodeOf(err))
				return
			}
			require.NoError(t, err)
			require.Equal(t, tc.wantProfile, got.GetProfileId())
		})
	}
}
