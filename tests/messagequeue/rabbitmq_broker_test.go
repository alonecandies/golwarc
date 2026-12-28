package messagequeue_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	messagequeue "github.com/alonecandies/golwarc/message-queue"
	amqp "github.com/rabbitmq/amqp091-go"
)

// Except for the unreachable case, these need a broker and are skipped unless
// TEST_RABBITMQ_URL is set, e.g. amqp://guest:guest@localhost:5672/.

func rabbit(t *testing.T) (*messagequeue.RabbitMQClient, string) {
	t.Helper()
	url := os.Getenv("TEST_RABBITMQ_URL")
	if url == "" {
		t.Skip("TEST_RABBITMQ_URL not set")
	}
	client, err := messagequeue.NewRabbitMQClient(messagequeue.RabbitMQConfig{URL: url})
	if err != nil {
		t.Fatalf("NewRabbitMQClient() error = %v", err)
	}
	t.Cleanup(func() { _ = client.Close() })
	return client, fmt.Sprintf("golwarc-test-%d", time.Now().UnixNano())
}

// queue declares a queue and removes it after the test.
func queue(t *testing.T, client *messagequeue.RabbitMQClient, name string) {
	t.Helper()
	if _, err := client.DeclareQueue(name, true); err != nil {
		t.Fatalf("DeclareQueue() error = %v", err)
	}
	t.Cleanup(func() { _ = client.DeleteQueue(name) })
}

func publish(t *testing.T, client *messagequeue.RabbitMQClient, name string, bodies ...string) {
	t.Helper()
	for _, body := range bodies {
		if err := client.Publish(context.Background(), name, []byte(body)); err != nil {
			t.Fatalf("Publish() error = %v", err)
		}
	}
}

func receive(t *testing.T, msgs <-chan amqp.Delivery) amqp.Delivery {
	t.Helper()
	select {
	case msg, ok := <-msgs:
		if !ok {
			t.Fatal("delivery channel closed")
		}
		return msg
	case <-time.After(10 * time.Second):
		t.Fatal("no delivery")
	}
	return amqp.Delivery{}
}

func assertNoDelivery(t *testing.T, msgs <-chan amqp.Delivery) {
	t.Helper()
	select {
	case msg := <-msgs:
		t.Errorf("unexpected delivery %q", msg.Body)
	case <-time.After(500 * time.Millisecond):
	}
}

func TestNewRabbitMQClient_Unreachable(t *testing.T) {
	client, err := messagequeue.NewRabbitMQClient(messagequeue.RabbitMQConfig{URL: "amqp://guest:guest@127.0.0.1:1/"})
	if client != nil || err == nil || !strings.Contains(err.Error(), "failed to connect to RabbitMQ") {
		t.Errorf("NewRabbitMQClient() = %v, %v, want a connection error", client, err)
	}
}

func TestRabbitMQ_ConsumeAcknowledges(t *testing.T) {
	client, name := rabbit(t)
	queue(t, client, name)
	publish(t, client, name, "one", "two")

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	var got []string
	err := client.Consume(ctx, name, func(body []byte) error {
		got = append(got, string(body))
		if len(got) == 2 {
			time.AfterFunc(500*time.Millisecond, cancel)
		}
		return nil
	})
	if !errors.Is(err, context.Canceled) || strings.Join(got, ",") != "one,two" {
		t.Fatalf("Consume() = %v with %v, want one,two then context.Canceled", err, got)
	}

	// Unacknowledged messages would return to the queue when the channel closes.
	if err := client.Reconnect(); err != nil {
		t.Fatalf("Reconnect() error = %v", err)
	}
	if n, err := client.PurgeQueue(name); err != nil || n != 0 {
		t.Errorf("%d messages left after handling, %v; they were not acked", n, err)
	}
}

func TestRabbitMQ_FailedMessageIsRequeued(t *testing.T) {
	client, name := rabbit(t)
	queue(t, client, name)
	publish(t, client, name, "retry-me")

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	failure := errors.New("cannot process")
	if err := client.Consume(ctx, name, func([]byte) error { return failure }); !errors.Is(err, failure) {
		t.Fatalf("Consume() error = %v, want the handler's error", err)
	}

	// Consume leaves its subscription open, so drop the channel to read again.
	if err := client.Reconnect(); err != nil {
		t.Fatalf("Reconnect() error = %v", err)
	}
	msgs, err := client.ConsumeWithManualAck(name)
	if err != nil {
		t.Fatalf("ConsumeWithManualAck() error = %v", err)
	}
	msg := receive(t, msgs)
	if string(msg.Body) != "retry-me" || !msg.Redelivered {
		t.Errorf("redelivery = %q (redelivered %v)", msg.Body, msg.Redelivered)
	}
	if err := msg.Ack(false); err != nil {
		t.Errorf("Ack() error = %v", err)
	}
}

func TestRabbitMQ_RoutingAndHeaders(t *testing.T) {
	client, name := rabbit(t)
	queue(t, client, name)
	exchange := name + "-ex"
	if err := client.DeclareExchange(exchange, "direct"); err != nil {
		t.Fatalf("DeclareExchange() error = %v", err)
	}
	defer func() { _ = client.GetChannel().ExchangeDelete(exchange, false, false) }()
	if err := client.BindQueue(name, exchange, "wanted"); err != nil {
		t.Fatalf("BindQueue() error = %v", err)
	}
	msgs, err := client.ConsumeWithManualAck(name)
	if err != nil {
		t.Fatalf("ConsumeWithManualAck() error = %v", err)
	}

	ctx := context.Background()
	for key, body := range map[string]string{"other": "dropped", "wanted": "routed"} {
		if err := client.PublishToExchange(ctx, exchange, key, []byte(body)); err != nil {
			t.Fatalf("PublishToExchange() error = %v", err)
		}
	}
	msg := receive(t, msgs)
	if string(msg.Body) != "routed" || msg.ContentType != "text/plain" || msg.Exchange != exchange {
		t.Errorf("delivery = %q type %q via %q", msg.Body, msg.ContentType, msg.Exchange)
	}
	assertNoDelivery(t, msgs)

	if err := client.PublishWithHeaders(ctx, name, []byte("h"), amqp.Table{"trace": "abc"}); err != nil {
		t.Fatalf("PublishWithHeaders() error = %v", err)
	}
	if msg = receive(t, msgs); msg.Headers["trace"] != "abc" {
		t.Errorf("headers = %v", msg.Headers)
	}
}

func TestRabbitMQ_Limits(t *testing.T) {
	client, name := rabbit(t)

	// Queue arguments are applied: only the newest message is kept.
	if _, err := client.DeclareQueueWithArgs(name+"-capped", false, amqp.Table{"x-max-length": int32(1)}); err != nil {
		t.Fatalf("DeclareQueueWithArgs() error = %v", err)
	}
	defer func() { _ = client.DeleteQueue(name + "-capped") }()
	publish(t, client, name+"-capped", "old", "new")
	time.Sleep(500 * time.Millisecond)
	if n, err := client.PurgeQueue(name + "-capped"); err != nil || n != 1 {
		t.Errorf("PurgeQueue() = %d, %v, want 1", n, err)
	}

	// Prefetch holds back the second message until the first is acked.
	queue(t, client, name)
	if err := client.SetQoS(1, 0, false); err != nil {
		t.Fatalf("SetQoS() error = %v", err)
	}
	publish(t, client, name, "first", "second")
	msgs, err := client.ConsumeWithManualAck(name)
	if err != nil {
		t.Fatalf("ConsumeWithManualAck() error = %v", err)
	}
	first := receive(t, msgs)
	assertNoDelivery(t, msgs)
	if err := first.Ack(false); err != nil {
		t.Fatalf("Ack() error = %v", err)
	}
	if second := receive(t, msgs); string(second.Body) != "second" {
		t.Errorf("second delivery = %q", second.Body)
	}
}

func TestRabbitMQ_CloseAndReconnect(t *testing.T) {
	client, name := rabbit(t)
	queue(t, client, name)

	if err := client.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}
	if !client.IsClosed() {
		t.Error("IsClosed() = false after Close()")
	}
	if err := client.Publish(context.Background(), name, []byte("x")); err == nil {
		t.Error("Publish() on a closed client should fail")
	}

	if err := client.Reconnect(); err != nil {
		t.Fatalf("Reconnect() error = %v", err)
	}
	if client.IsClosed() {
		t.Error("IsClosed() = true after Reconnect()")
	}
	publish(t, client, name, "after")

	// A consumer learns when its channel goes away.
	done := make(chan error, 1)
	started := make(chan struct{}, 1)
	channel := client.GetChannel()
	go func() {
		done <- client.Consume(context.Background(), name, func([]byte) error { started <- struct{}{}; return nil })
	}()
	select {
	case <-started:
	case <-time.After(10 * time.Second):
		t.Fatal("consumer never received")
	}
	if err := channel.Close(); err != nil {
		t.Fatalf("close channel: %v", err)
	}
	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), "channel closed") {
			t.Errorf("Consume() error = %v, want channel closed", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Consume() did not return")
	}
	if err := client.Consume(context.Background(), name, nil); err == nil {
		t.Error("Consume() on a closed channel should fail")
	}
	if err := client.Reconnect(); err != nil {
		t.Fatalf("Reconnect() after a channel failure: %v", err)
	}
	publish(t, client, name, "again")
}
