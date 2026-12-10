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

package state

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dapr/go-sdk/client"
)

type ttlStateClient struct {
	client.Client
	data map[string][]byte
	ops  []*client.ActorStateOperation
}

func (c *ttlStateClient) GetActorState(_ context.Context, in *client.GetActorStateRequest) (*client.GetActorStateResponse, error) {
	return &client.GetActorStateResponse{Data: c.data[in.KeyName]}, nil
}

func (c *ttlStateClient) SaveStateTransactionally(_ context.Context, _, _ string, operations []*client.ActorStateOperation) error {
	for _, op := range operations {
		if op.OperationType == string(Remove) {
			delete(c.data, op.Key)
		} else {
			c.data[op.Key] = op.Value
		}
	}
	c.ops = append(c.ops, operations...)
	return nil
}

func TestStateManagerTTLExpiresCachedState(t *testing.T) {
	ctx := context.Background()
	fake := &ttlStateClient{data: map[string][]byte{}}
	sm := NewActorStateManagerContext("testActor", "test-0", NewDaprStateAsyncProvider(fake))

	require.NoError(t, sm.SetWithTTL(ctx, "key", "value", time.Second))
	require.NoError(t, sm.Save(ctx))

	// The runtime deletes the key once the TTL passes.
	delete(fake.data, "key")

	var got string
	require.NoError(t, sm.Get(ctx, "key", &got))
	assert.Equal(t, "value", got)

	time.Sleep(1100 * time.Millisecond)

	ok, err := sm.Contains(ctx, "key")
	require.NoError(t, err)
	assert.False(t, ok)
	require.Error(t, sm.Get(ctx, "key", &got))
}

func TestStateManagerTTLBelowOneSecondIsNotExpired(t *testing.T) {
	ctx := context.Background()
	fake := &ttlStateClient{data: map[string][]byte{}}
	sm := NewActorStateManagerContext("testActor", "test-0", NewDaprStateAsyncProvider(fake))

	require.NoError(t, sm.SetWithTTL(ctx, "key", "value", 500*time.Millisecond))
	require.NoError(t, sm.Save(ctx))
	delete(fake.data, "key")

	time.Sleep(600 * time.Millisecond)

	ok, err := sm.Contains(ctx, "key")
	require.NoError(t, err)
	assert.True(t, ok)
}

func TestStateManagerSetWithTTLOnCachedState(t *testing.T) {
	ctx := context.Background()
	fake := &ttlStateClient{data: map[string][]byte{"key": []byte(`"old"`)}}
	sm := NewActorStateManagerContext("testActor", "test-0", NewDaprStateAsyncProvider(fake))

	var got string
	require.NoError(t, sm.Get(ctx, "key", &got))
	require.NoError(t, sm.SetWithTTL(ctx, "key", "new", 10*time.Second))
	require.NoError(t, sm.Save(ctx))

	require.Len(t, fake.ops, 1)
	require.NotNil(t, fake.ops[0].TTLInSeconds)
	assert.Equal(t, int64(10), *fake.ops[0].TTLInSeconds)
}

func TestStateManagerGetMissingStateIsNotCached(t *testing.T) {
	ctx := context.Background()
	fake := &ttlStateClient{data: map[string][]byte{}}
	sm := NewActorStateManagerContext("testActor", "test-0", NewDaprStateAsyncProvider(fake))

	var got string
	require.Error(t, sm.Get(ctx, "key", &got))

	ok, err := sm.Contains(ctx, "key")
	require.NoError(t, err)
	assert.False(t, ok)
}
