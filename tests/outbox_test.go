package tests

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"billetera.local/ms-usuarios/internal/outbox"
	"billetera.local/ms-usuarios/internal/users"
	"billetera.local/ms-usuarios/migrations"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/segmentio/kafka-go"
)

type senderFunc func(context.Context, string, []byte) error

func (f senderFunc) Send(ctx context.Context, key string, payload []byte) error {
	return f(ctx, key, payload)
}

func outboxAccount(t *testing.T, pool *pgxpool.Pool) (users.Registration, *users.Service) {
	t.Helper()
	ctx := context.Background()
	if err := migrations.Apply(ctx, pool); err != nil {
		t.Fatal(err)
	}
	service := users.New(pool)
	account, err := service.Register(ctx, users.RegisterInput{Email: "outbox@example.test", Name: "Private Name", Password: accountPassword})
	if err != nil {
		t.Fatal(err)
	}
	return account, service
}

func TestOutboxRetryAndOriginalData(t *testing.T) {
	pool := database(t)
	account, service := outboxAccount(t, pool)
	ctx := context.Background()
	var values [][]byte
	fail := true
	sender := senderFunc(func(_ context.Context, key string, payload []byte) error {
		if key != account.Profile.ID {
			t.Fatal("wrong partition key")
		}
		values = append(values, append([]byte(nil), payload...))
		if fail {
			return errors.New("broker unavailable; secret must not be logged")
		}
		return nil
	})
	publisher := outbox.New(pool, sender, time.Second)
	if worked, err := publisher.DispatchOne(ctx); !worked || err == nil {
		t.Fatal("failed delivery was marked successful")
	}
	var pending bool
	var attempts int
	if err := pool.QueryRow(ctx, "SELECT publicado_en IS NULL,intentos FROM outbox_eventos").Scan(&pending, &attempts); err != nil || !pending || attempts != 1 {
		t.Fatal("failed delivery not retained")
	}
	if worked, err := publisher.DispatchOne(ctx); worked || err != nil {
		t.Fatal("backoff ignored")
	}
	if _, err := pool.Exec(ctx, "UPDATE outbox_eventos SET proximo_intento_en=clock_timestamp()"); err != nil {
		t.Fatal(err)
	}
	fail = false
	if worked, err := publisher.DispatchOne(ctx); !worked || err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(values[0], values[1]) {
		t.Fatal("retry changed event envelope")
	}
	var envelope outbox.Envelope
	if err := json.Unmarshal(values[1], &envelope); err != nil || envelope.Type != "UsuarioRegistrado" || envelope.SchemaVersion != 1 || string(envelope.Data) != "{}" || envelope.UserID != envelope.AggregateID || envelope.CorrelationID == "" {
		t.Fatal("wrong registration contract")
	}
	if strings.Contains(string(values[1]), "Private Name") || strings.Contains(string(values[1]), "@example.test") {
		t.Fatal("private data leaked")
	}
	if worked, err := publisher.DispatchOne(ctx); worked || err != nil {
		t.Fatal("published event sent again")
	}
	login, err := service.Login(ctx, "outbox@example.test", accountPassword)
	if err != nil {
		t.Fatal(err)
	}
	prefs := account.Preferences
	prefs.MaximumAmount = 4000
	if _, err = service.UpdatePreferences(ctx, login.Token, prefs, 1); err != nil {
		t.Fatal(err)
	}
	prefs.MaximumAmount = 5000
	if _, err = service.UpdatePreferences(ctx, login.Token, prefs, 2); err != nil {
		t.Fatal(err)
	}
	if _, err = publisher.DispatchOne(ctx); err != nil {
		t.Fatal(err)
	}
	if err = json.Unmarshal(values[2], &envelope); err != nil {
		t.Fatal(err)
	}
	var data map[string]any
	if err = json.Unmarshal(envelope.Data, &data); err != nil || data["versionPreferencias"] != "2" || data["zonaHorariaCambio"] != false {
		t.Fatal("old event reconstructed from current preferences")
	}
}

func TestOutboxConcurrentWorkersAndOwnerHead(t *testing.T) {
	pool := database(t)
	account, _ := outboxAccount(t, pool)
	ctx := context.Background()
	_, err := pool.Exec(ctx, `INSERT INTO outbox_eventos(evento_id,usuario_id,tipo,agregado_id,correlacion_id,datos,ocurrido_en)
 SELECT 'aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa'::uuid,usuario_id,'PreferenciasActualizadas',agregado_id,correlacion_id,
 '{"versionPreferencias":"2","zonaHorariaCambio":false}'::jsonb,ocurrido_en+interval '1 second' FROM outbox_eventos`)
	if err != nil {
		t.Fatal(err)
	}
	entered, release := make(chan struct{}), make(chan struct{})
	sender := senderFunc(func(context.Context, string, []byte) error { close(entered); <-release; return nil })
	first := outbox.New(pool, sender, time.Second)
	finished := make(chan error, 1)
	go func() { _, err := first.DispatchOne(ctx); finished <- err }()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("worker did not acquire row")
	}
	second := outbox.New(pool, senderFunc(func(context.Context, string, []byte) error { t.Error("locked owner overtaken"); return nil }), time.Second)
	worked, secondErr := second.DispatchOne(ctx)
	close(release)
	if err = <-finished; err != nil {
		t.Fatal(err)
	}
	if worked || secondErr != nil {
		t.Fatal("second worker selected locked row or later owner event")
	}
	var count int
	if err = pool.QueryRow(ctx, "SELECT count(*) FROM outbox_eventos WHERE usuario_id=$1 AND publicado_en IS NOT NULL", account.Profile.ID).Scan(&count); err != nil || count != 1 {
		t.Fatal("concurrent duplicate")
	}
}

func TestOutboxAckThenDatabaseFailureKeepsSameEvent(t *testing.T) {
	pool := database(t)
	outboxAccount(t, pool)
	ctx := context.Background()
	_, err := pool.Exec(ctx, `CREATE FUNCTION fail_publication() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'simulated mark failure'; END $$;
 CREATE TRIGGER fail_publication BEFORE UPDATE OF publicado_en ON outbox_eventos FOR EACH ROW EXECUTE FUNCTION fail_publication()`)
	if err != nil {
		t.Fatal(err)
	}
	var values [][]byte
	sender := senderFunc(func(_ context.Context, _ string, payload []byte) error {
		values = append(values, append([]byte(nil), payload...))
		return nil
	})
	publisher := outbox.New(pool, sender, time.Second)
	if _, err = publisher.DispatchOne(ctx); err == nil {
		t.Fatal("database mark failure ignored")
	}
	if _, err = pool.Exec(ctx, "DROP TRIGGER fail_publication ON outbox_eventos"); err != nil {
		t.Fatal(err)
	}
	if _, err = publisher.DispatchOne(ctx); err != nil {
		t.Fatal(err)
	}
	if len(values) != 2 || !bytes.Equal(values[0], values[1]) {
		t.Fatal("uncertain delivery changed eventoId or payload")
	}
}

func TestOutboxInvalidPayloadRemainsPending(t *testing.T) {
	pool := database(t)
	outboxAccount(t, pool)
	ctx := context.Background()
	if _, err := pool.Exec(ctx, `UPDATE outbox_eventos SET datos='{"email":"private@example.test"}'::jsonb`); err != nil {
		t.Fatal(err)
	}
	publisher := outbox.New(pool, senderFunc(func(context.Context, string, []byte) error { t.Fatal("private payload sent"); return nil }), time.Second)
	if _, err := publisher.DispatchOne(ctx); err == nil {
		t.Fatal("unsupported payload accepted")
	}
	var pending bool
	if err := pool.QueryRow(ctx, "SELECT publicado_en IS NULL AND intentos=1 FROM outbox_eventos").Scan(&pending); err != nil || !pending {
		t.Fatal("invalid event lost")
	}
}

func handshake(t *testing.T, directory, request, response string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(directory, request), []byte("ready"), 0600); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(90 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(filepath.Join(directory, response)); err == nil {
			return
		}
		time.Sleep(200 * time.Millisecond)
	}
	t.Fatalf("orchestrator did not respond: %s", response)
}

func TestKafkaLiveBrokerRecovery(t *testing.T) {
	address := os.Getenv("OUTBOX_TEST_KAFKA_BROKER")
	if address == "" {
		t.Skip("define OUTBOX_TEST_KAFKA_BROKER for real broker integration")
	}
	pool := database(t)
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()
	if err := migrations.Apply(ctx, pool); err != nil {
		t.Fatal(err)
	}
	connection, err := kafka.DialContext(ctx, "tcp", address)
	if err != nil {
		t.Fatal(err)
	}
	controller, err := connection.Controller()
	_ = connection.Close()
	if err != nil {
		t.Fatal(err)
	}
	admin, err := kafka.DialContext(ctx, "tcp", net.JoinHostPort(controller.Host, strconv.Itoa(controller.Port)))
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()
	topic := "usuarios-test-" + time.Now().UTC().Format("20060102150405.000000000")
	if err = admin.CreateTopics(kafka.TopicConfig{Topic: topic, NumPartitions: 3, ReplicationFactor: 1}); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = admin.DeleteTopics(topic) }()
	control := os.Getenv("KAFKA_TEST_CONTROL_DIR")
	if control != "" {
		handshake(t, control, "stop-broker", "broker-down")
	}
	// Identity still commits while the actual broker is stopped by the test script.
	service := users.New(pool)
	account, err := service.Register(ctx, users.RegisterInput{Email: "kafka@example.test", Name: "Private Kafka User", Password: accountPassword})
	if err != nil {
		t.Fatal(err)
	}
	login, err := service.Login(ctx, "kafka@example.test", accountPassword)
	if err != nil {
		t.Fatal(err)
	}
	prefs := account.Preferences
	prefs.TimeZone = "UTC"
	if _, err = service.UpdatePreferences(ctx, login.Token, prefs, 1); err != nil {
		t.Fatal(err)
	}
	sender := outbox.NewKafkaSender([]string{address}, topic, time.Second)
	defer sender.Close()
	publisher := outbox.New(pool, sender, time.Second)
	if control != "" {
		if worked, err := publisher.DispatchOne(ctx); !worked || err == nil {
			t.Fatal("broker outage was not detected")
		}
		var count int
		if err = pool.QueryRow(ctx, "SELECT count(*) FROM outbox_eventos WHERE publicado_en IS NULL").Scan(&count); err != nil || count != 2 {
			t.Fatal("broker outage lost events")
		}
		handshake(t, control, "start-broker", "broker-up")
	}
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		_, _ = publisher.DispatchOne(ctx)
		var remaining int
		if err = pool.QueryRow(ctx, "SELECT count(*) FROM outbox_eventos WHERE publicado_en IS NULL").Scan(&remaining); err != nil {
			t.Fatal(err)
		}
		if remaining == 0 {
			break
		}
		time.Sleep(250 * time.Millisecond)
	}
	var remaining int
	if err = pool.QueryRow(ctx, "SELECT count(*) FROM outbox_eventos WHERE publicado_en IS NULL").Scan(&remaining); err != nil || remaining != 0 {
		t.Fatal("outbox did not recover")
	}
	reader := kafka.NewReader(kafka.ReaderConfig{Brokers: []string{address}, Topic: topic, GroupID: topic, StartOffset: kafka.FirstOffset, MinBytes: 1, MaxBytes: 100000, MaxWait: time.Second})
	defer reader.Close()
	seen := map[string]bool{}
	read, finish := context.WithTimeout(ctx, 20*time.Second)
	defer finish()
	for len(seen) < 2 {
		message, err := reader.ReadMessage(read)
		if err != nil {
			t.Fatal(err)
		}
		var event outbox.Envelope
		if err = json.Unmarshal(message.Value, &event); err != nil {
			t.Fatal(err)
		}
		if string(message.Key) != account.Profile.ID || event.UserID != account.Profile.ID || event.AggregateID != account.Profile.ID || event.CorrelationID == "" || event.SchemaVersion != 1 {
			t.Fatal("wrong Kafka envelope/key")
		}
		var original string
		if err = pool.QueryRow(ctx, "SELECT tipo FROM outbox_eventos WHERE evento_id=$1 AND publicado_en IS NOT NULL", event.EventID).Scan(&original); err != nil || original != event.Type {
			t.Fatal("Kafka event does not match acknowledged outbox")
		}
		if event.Type == "PreferenciasActualizadas" && !bytes.Contains(event.Data, []byte(`"2"`)) {
			t.Fatal("missing exact preference version")
		}
		if strings.Contains(string(message.Value), "@example.test") || strings.Contains(string(message.Value), "Private Kafka") || strings.Contains(string(message.Value), login.Token) {
			t.Fatal("private data in Kafka")
		}
		seen[event.Type] = true
	}
	if !seen["UsuarioRegistrado"] || !seen["PreferenciasActualizadas"] {
		t.Fatal("missing domain event")
	}
}
