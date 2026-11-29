package outbox

import (
	"context"
	"time"

	"github.com/segmentio/kafka-go"
)

type KafkaSender struct {
	writer    *kafka.Writer
	transport *kafka.Transport
}

func NewKafkaSender(brokers []string, topic string, timeout time.Duration) *KafkaSender {
	transport := &kafka.Transport{DialTimeout: timeout, ClientID: "billetera-ms-usuarios"}
	return &KafkaSender{transport: transport, writer: &kafka.Writer{
		Addr: kafka.TCP(brokers...), Topic: topic, Balancer: &kafka.Hash{},
		RequiredAcks: kafka.RequireAll, Async: false, MaxAttempts: 1, BatchSize: 1,
		ReadTimeout: timeout, WriteTimeout: timeout, Transport: transport, AllowAutoTopicCreation: false,
	}}
}

func (k *KafkaSender) Send(ctx context.Context, owner string, payload []byte) error {
	// A timeout is an uncertain outcome. Retrying preserves the original eventoId;
	// the payload has its own immutable allocation and is never reused by the worker.
	return k.writer.WriteMessages(ctx, kafka.Message{Key: []byte(owner), Value: payload})
}
func (k *KafkaSender) Close() error {
	err := k.writer.Close()
	k.transport.CloseIdleConnections()
	return err
}
