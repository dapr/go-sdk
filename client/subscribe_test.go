/*
Copyright 2026 The Dapr Authors
Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at
    http://www.apache.org/licenses/LICENSE-2.0
Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package client

import (
	"context"
	"net"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"

	pb "github.com/dapr/dapr/pkg/proto/runtime/v1"
)

func TestSubscriptionRecoversAfterSidecarDowntime(t *testing.T) {
	server := &topicSubscriptionTestServer{reconnectCode: codes.Unavailable}
	client := newTopicSubscriptionTestClient(t, server)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	sub, err := client.Subscribe(ctx, SubscriptionOptions{
		PubsubName: "orders",
		Topic:      "placed",
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = sub.Close() })

	first, err := sub.Receive()
	require.NoError(t, err)
	require.Equal(t, "before-restart", first.ID)
	require.NoError(t, first.Success())

	resumed, err := sub.Receive()
	require.NoError(t, err)
	require.Equal(t, "after-restart", resumed.ID)
	require.EqualValues(t, 4, server.attempts.Load())
	require.Error(t, first.Success(), "an old response must not be sent on the replacement stream")
	require.NoError(t, resumed.Success())
}

func TestSubscriptionReconnectReturnsPermanentError(t *testing.T) {
	server := &topicSubscriptionTestServer{reconnectCode: codes.PermissionDenied}
	client := newTopicSubscriptionTestClient(t, server)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	sub, err := client.Subscribe(ctx, SubscriptionOptions{PubsubName: "orders", Topic: "placed"})
	require.NoError(t, err)
	t.Cleanup(func() { _ = sub.Close() })

	msg, err := sub.Receive()
	require.NoError(t, err)
	require.NoError(t, msg.Success())
	_, err = sub.Receive()
	require.Equal(t, codes.PermissionDenied, status.Code(err))
	require.EqualValues(t, 2, server.attempts.Load())
}

func TestSubscriptionCloseCancelsReconnect(t *testing.T) {
	server := &topicSubscriptionTestServer{reconnecting: make(chan struct{})}
	client := newTopicSubscriptionTestClient(t, server)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	sub, err := client.Subscribe(ctx, SubscriptionOptions{PubsubName: "orders", Topic: "placed"})
	require.NoError(t, err)
	t.Cleanup(func() { _ = sub.Close() })

	msg, err := sub.Receive()
	require.NoError(t, err)
	require.NoError(t, msg.Success())

	result := make(chan error, 1)
	go func() {
		_, err := sub.Receive()
		result <- err
	}()
	recvWithTimeout(t, server.reconnecting)
	require.NoError(t, sub.Close())
	require.ErrorIs(t, recvWithTimeout(t, result), context.Canceled)
	require.EqualValues(t, 2, server.attempts.Load())
}

func newTopicSubscriptionTestClient(t *testing.T, handler pb.DaprServer) Client {
	t.Helper()
	server := grpc.NewServer()
	pb.RegisterDaprServer(server, handler)
	listener := bufconn.Listen(testBufSize)
	go func() { _ = server.Serve(listener) }()

	conn, err := grpc.NewClient("passthrough:///bufnet",
		grpc.WithContextDialer(func(context.Context, string) (net.Conn, error) {
			return listener.Dial()
		}),
		grpc.WithTransportCredentials(insecure.NewCredentials()),
	)
	require.NoError(t, err)
	t.Cleanup(func() {
		_ = conn.Close()
		server.Stop()
		_ = listener.Close()
	})
	return NewClientWithConnection(conn)
}

type topicSubscriptionTestServer struct {
	pb.UnimplementedDaprServer
	attempts      atomic.Int32
	reconnectCode codes.Code
	reconnecting  chan struct{}
}

func (s *topicSubscriptionTestServer) SubscribeTopicEventsAlpha1(stream pb.Dapr_SubscribeTopicEventsAlpha1Server) error {
	attempt := s.attempts.Add(1)
	initial, err := stream.Recv()
	if err != nil {
		return err
	}
	if initial.GetInitialRequest().GetPubsubName() != "orders" ||
		initial.GetInitialRequest().GetTopic() != "placed" {
		return status.Error(codes.InvalidArgument, "incorrect subscription")
	}

	if attempt == 2 || attempt == 3 {
		if s.reconnecting != nil {
			close(s.reconnecting)
			<-stream.Context().Done()
			return stream.Context().Err()
		}
		return status.Error(s.reconnectCode, "subscription registration failed")
	}

	if err = stream.Send(&pb.SubscribeTopicEventsResponseAlpha1{
		SubscribeTopicEventsResponseType: &pb.SubscribeTopicEventsResponseAlpha1_InitialResponse{
			InitialResponse: &pb.SubscribeTopicEventsResponseInitialAlpha1{},
		},
	}); err != nil {
		return err
	}

	id := "after-restart"
	if attempt == 1 {
		id = "before-restart"
	}
	if err = stream.Send(&pb.SubscribeTopicEventsResponseAlpha1{
		SubscribeTopicEventsResponseType: &pb.SubscribeTopicEventsResponseAlpha1_EventMessage{
			EventMessage: &pb.TopicEventRequest{Id: id},
		},
	}); err != nil {
		return err
	}
	if _, err = stream.Recv(); err != nil {
		return err
	}
	return status.Error(codes.Unavailable, "sidecar stopped")
}
