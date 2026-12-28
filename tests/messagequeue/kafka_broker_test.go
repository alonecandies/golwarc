package messagequeue_test

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"strings"
	"testing"
	"time"

	messagequeue "github.com/alonecandies/golwarc/message-queue"
	"github.com/segmentio/kafka-go"
)

// The producer is synchronous: a broker that cannot be used must surface as an
// error to the caller, never as a silently dropped message.
func TestKafkaProducer_ReportsDeliveryFailure(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer ln.Close()
	go func() {
		for {
			conn, acceptErr := ln.Accept()
			if acceptErr != nil {
				return
			}
			_ = conn.Close()
		}
	}()

	producer := messagequeue.NewKafkaProducer(messagequeue.KafkaProducerConfig{Brokers: []string{ln.Addr().String()}, Topic: "t"})
	defer producer.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	for name, send := range map[string]func() error{
		"Produce": func() error { return producer.Produce(ctx, []byte("k"), []byte("v")) },
		"ProduceWithHeaders": func() error {
			return producer.ProduceWithHeaders(ctx, []byte("k"), []byte("v"), map[string]string{"a": "b"})
		},
		"ProduceBatch": func() error { return producer.ProduceBatch(ctx, []kafka.Message{{Value: []byte("v")}}) },
	} {
		if err = send(); err == nil {
			t.Errorf("%s returned nil although nothing was delivered", name)
		}
	}

	// Producers share a connection pool that remembers failures per address, so
	// cancellation is checked against a broker that has not been tried yet. It
	// accepts connections and never answers.
	silent, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer silent.Close()
	fresh := messagequeue.NewKafkaProducer(messagequeue.KafkaProducerConfig{Brokers: []string{silent.Addr().String()}, Topic: "t"})
	defer fresh.Close()
	canceled, stop := context.WithCancel(context.Background())
	stop()
	if err := fresh.Produce(canceled, nil, []byte("v")); !errors.Is(err, context.Canceled) {
		t.Errorf("Produce(canceled) error = %v, want context.Canceled", err)
	}
}

// kafkaTopic creates a one-partition topic on the broker in TEST_KAFKA_BROKERS,
// or skips the test when it is not set.
func kafkaTopic(t *testing.T) (brokers []string, topic string) {
	t.Helper()
	env := os.Getenv("TEST_KAFKA_BROKERS")
	if env == "" {
		t.Skip("TEST_KAFKA_BROKERS not set")
	}
	brokers = strings.Split(env, ",")
	topic = fmt.Sprintf("golwarc-test-%d", time.Now().UnixNano())

	client := &kafka.Client{Addr: kafka.TCP(brokers...), Timeout: 30 * time.Second}
	resp, err := client.CreateTopics(context.Background(), &kafka.CreateTopicsRequest{
		Topics: []kafka.TopicConfig{{Topic: topic, NumPartitions: 1, ReplicationFactor: 1}},
	})
	if err == nil {
		err = resp.Errors[topic]
	}
	if err != nil {
		t.Fatalf("create topic: %v", err)
	}
	t.Cleanup(func() {
		_, _ = client.DeleteTopics(context.Background(), &kafka.DeleteTopicsRequest{Topics: []string{topic}})
	})
	return brokers, topic
}

func kafkaContext(t *testing.T) context.Context {
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	t.Cleanup(cancel)
	return ctx
}

// consumeUntil runs Consume until the handler has accepted want messages, then
// gives the commit time to happen and stops.
func consumeUntil(t *testing.T, consumer *messagequeue.KafkaConsumer, want int) []kafka.Message {
	t.Helper()
	ctx, cancel := context.WithCancel(kafkaContext(t))
	defer cancel()
	var got []kafka.Message
	err := consumer.Consume(ctx, func(msg kafka.Message) error {
		got = append(got, msg)
		if len(got) == want {
			time.AfterFunc(2*time.Second, cancel)
		}
		return nil
	})
	if len(got) < want {
		t.Fatalf("consumed %d messages, want %d: %v", len(got), want, err)
	}
	if !errors.Is(err, context.Canceled) {
		t.Errorf("Consume() error = %v, want context.Canceled", err)
	}
	return got
}

func TestKafka_ProduceAndConsume(t *testing.T) {
	brokers, topic := kafkaTopic(t)
	ctx := kafkaContext(t)
	producer := messagequeue.NewKafkaProducer(messagequeue.KafkaProducerConfig{Brokers: brokers, Topic: topic})
	defer producer.Close()

	if err := producer.Produce(ctx, []byte("k1"), []byte("v1")); err != nil {
		t.Fatalf("Produce() error = %v", err)
	}
	if err := producer.ProduceWithHeaders(ctx, []byte("k2"), []byte("v2"), map[string]string{"trace": "abc"}); err != nil {
		t.Fatalf("ProduceWithHeaders() error = %v", err)
	}
	if err := producer.ProduceBatch(ctx, []kafka.Message{{Key: []byte("k3"), Value: []byte("v3")}, {Key: []byte("k4"), Value: []byte("v4")}}); err != nil {
		t.Fatalf("ProduceBatch() error = %v", err)
	}

	cfg := messagequeue.KafkaConsumerConfig{Brokers: brokers, Topic: topic, GroupID: topic + "-group"}
	consumer := messagequeue.NewKafkaConsumer(cfg)
	msgs := consumeUntil(t, consumer, 4)
	if err := consumer.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}
	for i, msg := range msgs {
		if string(msg.Key) != fmt.Sprintf("k%d", i+1) || string(msg.Value) != fmt.Sprintf("v%d", i+1) {
			t.Errorf("message %d = %s/%s", i, msg.Key, msg.Value)
		}
	}
	if h := msgs[1].Headers; len(h) != 1 || h[0].Key != "trace" || string(h[0].Value) != "abc" {
		t.Errorf("headers = %v", h)
	}

	// Handled messages were committed, so the group resumes after them.
	if err := producer.Produce(ctx, []byte("k5"), []byte("v5")); err != nil {
		t.Fatalf("Produce() error = %v", err)
	}
	again := messagequeue.NewKafkaConsumer(cfg)
	defer again.Close()
	msg, err := again.FetchMessage(ctx)
	if err != nil || string(msg.Value) != "v5" {
		t.Errorf("after commit, next message = %s, %v, want v5", msg.Value, err)
	}
}

func TestKafka_FailedMessageIsRedelivered(t *testing.T) {
	brokers, topic := kafkaTopic(t)
	ctx := kafkaContext(t)
	producer := messagequeue.NewKafkaProducer(messagequeue.KafkaProducerConfig{Brokers: brokers, Topic: topic})
	defer producer.Close()
	if err := producer.Produce(ctx, []byte("k"), []byte("retry-me")); err != nil {
		t.Fatalf("Produce() error = %v", err)
	}

	cfg := messagequeue.KafkaConsumerConfig{Brokers: brokers, Topic: topic, GroupID: topic + "-group"}
	failing := messagequeue.NewKafkaConsumer(cfg)
	failure := errors.New("cannot process")
	if err := failing.Consume(ctx, func(kafka.Message) error { return failure }); !errors.Is(err, failure) {
		t.Fatalf("Consume() error = %v, want the handler's error", err)
	}
	if err := failing.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}

	next := messagequeue.NewKafkaConsumer(cfg)
	defer next.Close()
	msg, err := next.FetchMessage(ctx)
	if err != nil || string(msg.Value) != "retry-me" {
		t.Fatalf("redelivery = %s, %v, want the failed message", msg.Value, err)
	}
	if err := next.CommitMessages(ctx, msg); err != nil {
		t.Errorf("CommitMessages() error = %v", err)
	}
}
