package clickhouse

import (
	"errors"
	"fmt"
	"io"
	"net"
	"testing"
	"time"

	"github.com/ClickHouse/ch-go/proto"
	ch "github.com/ClickHouse/clickhouse-go/v2"
)

func TestCheckStorageRejectsNativeQueryFailureDespiteSuccessfulPing(t *testing.T) {
	t.Parallel()
	var config net.ListenConfig
	listener, err := config.Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- rejectNativeQueries(listener) }()
	t.Cleanup(func() {
		if closeErr := listener.Close(); closeErr != nil {
			t.Error(closeErr)
		}
		if serveErr := <-done; serveErr != nil {
			t.Error(serveErr)
		}
	})
	client, err := NewClient("clickhouse://"+listener.Addr().String(), "default", 1, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	if pingErr := client.Conn().Ping(t.Context()); pingErr != nil {
		t.Fatalf("native ping must succeed in this failure mode: %v", pingErr)
	}
	err = client.CheckStorage(t.Context())
	exception, ok := errors.AsType[*ch.Exception](err)
	if !ok || exception.Code != int32(proto.ErrMemoryLimitExceeded) {
		t.Fatalf("storage check must report query rejection, got %v", err)
	}
	t.Log("native ping succeeded; storage query reported MEMORY_LIMIT_EXCEEDED (241)")
}

// This protocol fixture models the outage without exhausting a real server's memory.
func rejectNativeQueries(listener net.Listener) error {
	conn, err := listener.Accept()
	if errors.Is(err, net.ErrClosed) {
		return nil
	}
	if err != nil {
		return err
	}
	defer conn.Close()
	if deadlineErr := conn.SetDeadline(time.Now().Add(5 * time.Second)); deadlineErr != nil {
		return deadlineErr
	}
	reader := proto.NewReader(conn)
	packet, err := reader.UVarInt()
	if err != nil {
		return err
	}
	if proto.ClientCode(packet) != proto.ClientCodeHello {
		return fmt.Errorf("expected native hello, got %d", packet)
	}
	var clientHello proto.ClientHello
	if err := clientHello.Decode(reader); err != nil {
		return err
	}
	// Negotiate a revision before client addenda; only hello, ping and query are relevant here.
	const revision = 54405
	hello := proto.ServerHello{Name: "ClickHouse", Major: 26, Minor: 3, Revision: revision, Timezone: "UTC"}
	buffer := new(proto.Buffer)
	hello.EncodeAware(buffer, revision)
	if _, err := conn.Write(buffer.Buf); err != nil {
		return err
	}
	for {
		packet, err := reader.UVarInt()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		buffer.Reset()
		switch proto.ClientCode(packet) {
		case proto.ClientCodePing:
			proto.ServerCodePong.Encode(buffer)
		case proto.ClientCodeQuery:
			proto.ServerCodeException.Encode(buffer)
			exception := proto.Exception{
				Code:    proto.ErrMemoryLimitExceeded,
				Name:    "DB::Exception",
				Message: "MEMORY_LIMIT_EXCEEDED",
			}
			exception.EncodeAware(buffer, revision)
		default:
			return fmt.Errorf("unexpected native packet %d", packet)
		}
		if _, writeErr := conn.Write(buffer.Buf); writeErr != nil {
			return writeErr
		}
		if proto.ClientCode(packet) == proto.ClientCodeQuery {
			// Drain until the client closes so unread query bytes do not reset the exception response.
			_, err = io.Copy(io.Discard, conn)
			return err
		}
	}
}
