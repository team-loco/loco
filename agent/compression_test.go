package main

import (
	"context"
	"testing"

	"connectrpc.com/connect/v2"
	"github.com/google/uuid"

	agentv1 "github.com/team-loco/loco/gen/go/loco/agent/v1"
	"github.com/team-loco/loco/gen/go/loco/agent/v1/agentv1connect"
	"github.com/team-loco/loco/internal/rpc/rpctest"
)

// sizeSyncServer records the size of each message it receives, as sent and after decompression.
type sizeSyncServer struct {
	agentv1connect.UnimplementedAgentServiceHandler
	received chan connect.MessageStats
}

func (s *sizeSyncServer) Sync(ctx context.Context, stream agentv1connect.AgentServiceSyncServerStream) error {
	info, _ := connect.CallInfoForServerContext(ctx)
	for {
		if _, err := stream.Receive(); err != nil {
			return err
		}
		s.received <- info.ReceiveStats
	}
}

func TestSyncCompressesOnlyLargeMessages(t *testing.T) {
	handler := &sizeSyncServer{received: make(chan connect.MessageStats, 1)}
	server := connect.NewServer()
	agentv1connect.RegisterAgentServiceHandler(server, handler)
	srv := rpctest.HTTP2Server(t, server)
	client := agentv1connect.NewAgentServiceClient(connect.NewClient(controlPlaneRPC(srv.Client(), srv.URL)))
	stream, err := client.Sync(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	send := func(entries int) connect.MessageStats {
		t.Helper()
		inventory := &agentv1.Inventory{Complete: true}
		for range entries {
			inventory.Entries = append(inventory.Entries, &agentv1.InventoryEntry{
				PlacementId: uuid.NewString(), Revision: 1,
			})
		}
		if err := stream.Send(inventoryRequest(inventory)); err != nil {
			t.Fatal(err)
		}
		size := <-handler.received
		t.Logf("%d placements: %d bytes, %d compressed", entries, size.Size, size.CompressedSize)
		return size
	}

	if size := send(1); size.CompressedSize != 0 {
		t.Errorf("a %d-byte message was compressed to %d bytes", size.Size, size.CompressedSize)
	}
	// Random UUIDs in text shrink to a little over half.
	if size := send(inventoryChunkEntries); size.CompressedSize == 0 || size.CompressedSize > size.Size*2/3 {
		t.Errorf("a %d-byte message was sent as %d bytes, want under two thirds", size.Size, size.CompressedSize)
	}
}
