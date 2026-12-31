/*
Copyright 2024 The Dapr Authors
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
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pb "github.com/dapr/dapr/pkg/proto/runtime/v1"
	"github.com/dapr/go-sdk/service/common"
)

type SubscriptionHandleFunction func(event *common.TopicEvent) common.SubscriptionResponseStatus

const (
	subscriptionReconnectInitialBackoff = 200 * time.Millisecond
	subscriptionReconnectMaxBackoff     = 5 * time.Second
)

type SubscriptionOptions struct {
	PubsubName      string
	Topic           string
	DeadLetterTopic *string
	Metadata        map[string]string
}

type Subscription struct {
	ctx    context.Context
	cancel context.CancelFunc
	stream pb.Dapr_SubscribeTopicEventsAlpha1Client

	// lock serializes stream writes, closure and replacement.
	lock   sync.Mutex
	closed atomic.Bool
	// receiveLock serializes Recv calls and reconnects.
	receiveLock sync.Mutex

	createStream func(ctx context.Context, opts SubscriptionOptions) (pb.Dapr_SubscribeTopicEventsAlpha1Client, error)
	opts         SubscriptionOptions
}

type SubscriptionMessage struct {
	*common.TopicEvent
	sub    *Subscription
	stream pb.Dapr_SubscribeTopicEventsAlpha1Client
}

// Subscribe opens a topic stream. After the initial registration succeeds, Receive
// reconnects on transient errors until the context is canceled or Close is called.
func (c *GRPCClient) Subscribe(ctx context.Context, opts SubscriptionOptions) (*Subscription, error) {
	streamCtx, cancel := context.WithCancel(ctx)
	stream, err := c.subscribeInitialRequest(streamCtx, opts)
	if err != nil {
		cancel()
		return nil, err
	}

	s := &Subscription{
		ctx:          streamCtx,
		cancel:       cancel,
		stream:       stream,
		createStream: c.subscribeInitialRequest,
		opts:         opts,
	}

	return s, nil
}

func (c *GRPCClient) SubscribeWithHandler(ctx context.Context, opts SubscriptionOptions, handler SubscriptionHandleFunction) (func() error, error) {
	s, err := c.Subscribe(ctx, opts)
	if err != nil {
		return nil, err
	}

	go func() {
		defer s.Close()

		for {
			msg, err := s.Receive()
			if err != nil {
				if !s.closed.Load() {
					logger.Printf("Error receiving messages from subscription pubsub=%s topic=%s, closing subscription: %s",
						opts.PubsubName, opts.Topic, err)
				}
				return
			}

			go func() {
				if err := msg.respondStatus(handler(msg.TopicEvent)); err != nil {
					logger.Printf("Error responding to topic with event status pubsub=%s topic=%s message_id=%s: %s",
						opts.PubsubName, opts.Topic, msg.ID, err)
				}
			}()
		}
	}()

	return s.Close, nil
}

func (s *Subscription) Close() error {
	if !s.closed.CompareAndSwap(false, true) {
		return errors.New("subscription already closed")
	}

	// Unblock reads and writes before waiting to close the send side.
	s.cancel()
	return s.closeStreamOnly()
}

func (s *Subscription) Receive() (*SubscriptionMessage, error) {
	s.receiveLock.Lock()
	defer s.receiveLock.Unlock()

	for {
		stream := s.stream
		resp, err := stream.Recv()
		if err != nil {
			if ctxErr := s.ctx.Err(); ctxErr != nil {
				return nil, fmt.Errorf("subscription context closed: %w", ctxErr)
			}
			if !isRetryableSubscriptionError(err) {
				return nil, fmt.Errorf("receive subscription event: %w", err)
			}
			logger.Printf("Topic subscription stream interrupted, reconnecting: %v", err)
			if err = s.reconnect(); err != nil {
				return nil, err
			}
			continue
		}

		event := resp.GetEventMessage()
		data := any(event.GetData())
		if len(event.GetData()) > 0 {
			mediaType, _, err := mime.ParseMediaType(event.GetDataContentType())
			if err == nil {
				var v interface{}
				switch mediaType {
				case "application/json":
					if err := json.Unmarshal(event.GetData(), &v); err == nil {
						data = v
					}
				case "text/plain":
					// Assume UTF-8 encoded string.
					data = string(event.GetData())
				default:
					if strings.HasPrefix(mediaType, "application/") &&
						strings.HasSuffix(mediaType, "+json") {
						if err := json.Unmarshal(event.GetData(), &v); err == nil {
							data = v
						}
					}
				}
			}
		}

		topicEvent := &common.TopicEvent{
			ID:              event.GetId(),
			Source:          event.GetSource(),
			Type:            event.GetType(),
			SpecVersion:     event.GetSpecVersion(),
			DataContentType: event.GetDataContentType(),
			Data:            data,
			RawData:         event.GetData(),
			Topic:           event.GetTopic(),
			PubsubName:      event.GetPubsubName(),
		}

		return &SubscriptionMessage{
			sub:        s,
			stream:     stream,
			TopicEvent: topicEvent,
		}, nil
	}
}

func isRetryableSubscriptionError(err error) bool {
	if errors.Is(err, io.EOF) {
		return true
	}
	st, ok := status.FromError(err)
	return ok && (st.Code() == codes.Unavailable || st.Code() == codes.Unknown)
}

func (s *Subscription) reconnect() error {
	if err := s.closeStreamOnly(); err != nil {
		logger.Printf("Error closing interrupted subscription stream: %v", err)
	}

	backoff := subscriptionReconnectInitialBackoff
	for {
		select {
		case <-s.ctx.Done():
			return fmt.Errorf("subscription context closed: %w", s.ctx.Err())
		case <-time.After(backoff):
		}

		stream, err := s.createStream(s.ctx, s.opts)
		if ctxErr := s.ctx.Err(); ctxErr != nil {
			return fmt.Errorf("subscription context closed: %w", ctxErr)
		}
		if err != nil {
			if !isRetryableSubscriptionError(err) {
				return fmt.Errorf("re-subscribe failed: %w", err)
			}
			backoff = min(backoff*2, subscriptionReconnectMaxBackoff)
			continue
		}

		s.lock.Lock()
		s.stream = stream
		s.lock.Unlock()
		return nil
	}
}

func (s *SubscriptionMessage) Success() error {
	return s.respond(pb.TopicEventResponse_SUCCESS)
}

func (s *SubscriptionMessage) Retry() error {
	return s.respond(pb.TopicEventResponse_RETRY)
}

func (s *SubscriptionMessage) Drop() error {
	return s.respond(pb.TopicEventResponse_DROP)
}

func (s *SubscriptionMessage) respondStatus(status common.SubscriptionResponseStatus) error {
	var statuspb pb.TopicEventResponse_TopicEventResponseStatus
	switch status {
	case common.SubscriptionResponseStatusSuccess:
		statuspb = pb.TopicEventResponse_SUCCESS
	case common.SubscriptionResponseStatusRetry:
		statuspb = pb.TopicEventResponse_RETRY
	case common.SubscriptionResponseStatusDrop:
		statuspb = pb.TopicEventResponse_DROP
	default:
		return fmt.Errorf("unknown status, expected one of %s, %s, %s: %s",
			common.SubscriptionResponseStatusSuccess, common.SubscriptionResponseStatusRetry,
			common.SubscriptionResponseStatusDrop, status)
	}

	return s.respond(statuspb)
}

func (s *SubscriptionMessage) respond(status pb.TopicEventResponse_TopicEventResponseStatus) error {
	s.sub.lock.Lock()
	defer s.sub.lock.Unlock()

	if s.sub.closed.Load() || s.stream != s.sub.stream {
		return errors.New("subscription message stream is closed")
	}

	return s.stream.Send(&pb.SubscribeTopicEventsRequestAlpha1{
		SubscribeTopicEventsRequestType: &pb.SubscribeTopicEventsRequestAlpha1_EventProcessed{
			EventProcessed: &pb.SubscribeTopicEventsRequestProcessedAlpha1{
				Id:     s.ID,
				Status: &pb.TopicEventResponse{Status: status},
			},
		},
	})
}

func (c *GRPCClient) subscribeInitialRequest(ctx context.Context, opts SubscriptionOptions) (pb.Dapr_SubscribeTopicEventsAlpha1Client, error) {
	if len(opts.PubsubName) == 0 {
		return nil, errors.New("pubsub name required")
	}

	if len(opts.Topic) == 0 {
		return nil, errors.New("topic required")
	}

	stream, err := c.protoClient.SubscribeTopicEventsAlpha1(ctx)
	if err != nil {
		return nil, err
	}

	err = stream.Send(&pb.SubscribeTopicEventsRequestAlpha1{
		SubscribeTopicEventsRequestType: &pb.SubscribeTopicEventsRequestAlpha1_InitialRequest{
			InitialRequest: &pb.SubscribeTopicEventsRequestInitialAlpha1{
				PubsubName: opts.PubsubName, Topic: opts.Topic,
				Metadata: opts.Metadata, DeadLetterTopic: opts.DeadLetterTopic,
			},
		},
	})
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, errors.Join(err, stream.CloseSend())
	}

	resp, err := stream.Recv()
	if err != nil {
		return nil, errors.Join(err, stream.CloseSend())
	}

	switch resp.GetSubscribeTopicEventsResponseType().(type) {
	case *pb.SubscribeTopicEventsResponseAlpha1_InitialResponse:
	default:
		return nil, errors.Join(fmt.Errorf("unexpected initial response from server: %v", resp), stream.CloseSend())
	}

	return stream, nil
}

func (s *Subscription) closeStreamOnly() error {
	s.lock.Lock()
	defer s.lock.Unlock()

	if s.stream != nil {
		return s.stream.CloseSend()
	}
	return nil
}
