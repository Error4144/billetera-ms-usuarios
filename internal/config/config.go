package config

import (
	"fmt"
	"net"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

type Config struct {
	GRPCPort      int
	Postgres      *pgxpool.Config
	KafkaBrokers  []string
	SessionTTL    time.Duration
	SessionIdle   time.Duration
	OutboxEnabled bool
	OutboxTopic   string
	OutboxPoll    time.Duration
	OutboxTimeout time.Duration
}

func valueOrDefault(name, fallback string) string {
	if value := os.Getenv(name); value != "" {
		return value
	}
	return fallback
}

func port(name, fallback string) (int, error) {
	number, err := strconv.Atoi(valueOrDefault(name, fallback))
	if err != nil || number < 1 || number > 65535 {
		return 0, fmt.Errorf("%s debe ser un puerto válido", name)
	}
	return number, nil
}

func Load() (Config, error) {
	postgres, err := LoadDatabase()
	if err != nil {
		return Config{}, err
	}
	grpcPort, err := port("GRPC_PORT", "50051")
	if err != nil {
		return Config{}, err
	}
	if strings.TrimSpace(os.Getenv("KAFKA_BROKERS")) == "" {
		return Config{}, fmt.Errorf("falta KAFKA_BROKERS")
	}
	brokers := strings.Split(os.Getenv("KAFKA_BROKERS"), ",")
	for index, broker := range brokers {
		brokers[index] = strings.TrimSpace(broker)
		if _, _, err := net.SplitHostPort(brokers[index]); err != nil {
			return Config{}, fmt.Errorf("KAFKA_BROKERS debe contener direcciones host:puerto")
		}
	}
	ttl, err := time.ParseDuration(valueOrDefault("SESSION_TTL", "24h"))
	if err != nil || ttl <= 0 {
		return Config{}, fmt.Errorf("SESSION_TTL debe ser una duración positiva")
	}
	idle, err := time.ParseDuration(valueOrDefault("SESSION_IDLE_TIMEOUT", "30m"))
	if err != nil || idle <= 0 || idle > ttl {
		return Config{}, fmt.Errorf("SESSION_IDLE_TIMEOUT debe ser positiva y no superar SESSION_TTL")
	}
	enabled, err := strconv.ParseBool(valueOrDefault("OUTBOX_ENABLED", "true"))
	if err != nil {
		return Config{}, fmt.Errorf("OUTBOX_ENABLED debe ser booleano")
	}
	topic := valueOrDefault("KAFKA_USUARIOS_TOPIC", "billetera.usuarios.eventos.v1")
	if len(topic) > 249 || topic == "." || topic == ".." || !regexp.MustCompile(`^[a-zA-Z0-9._-]+$`).MatchString(topic) {
		return Config{}, fmt.Errorf("KAFKA_USUARIOS_TOPIC inválido")
	}
	poll, err := time.ParseDuration(valueOrDefault("OUTBOX_POLL_INTERVAL", "1s"))
	if err != nil || poll < 100*time.Millisecond || poll > time.Minute {
		return Config{}, fmt.Errorf("OUTBOX_POLL_INTERVAL debe estar entre 100ms y 1m")
	}
	timeout, err := time.ParseDuration(valueOrDefault("OUTBOX_PUBLISH_TIMEOUT", "5s"))
	if err != nil || timeout < time.Second || timeout > 30*time.Second {
		return Config{}, fmt.Errorf("OUTBOX_PUBLISH_TIMEOUT debe estar entre 1s y 30s")
	}
	return Config{GRPCPort: grpcPort, Postgres: postgres, KafkaBrokers: brokers, SessionTTL: ttl, SessionIdle: idle,
		OutboxEnabled: enabled, OutboxTopic: topic, OutboxPoll: poll, OutboxTimeout: timeout}, nil
}

// LoadDatabase lets migrations connect without requiring unrelated transports.
func LoadDatabase() (*pgxpool.Config, error) {
	for _, variable := range []string{"POSTGRES_HOST", "POSTGRES_DB", "POSTGRES_USER", "POSTGRES_PASSWORD"} {
		if strings.TrimSpace(os.Getenv(variable)) == "" {
			return nil, fmt.Errorf("falta %s", variable)
		}
	}
	postgresPort, err := port("POSTGRES_PORT", "5432")
	if err != nil {
		return nil, err
	}
	sslmode := valueOrDefault("POSTGRES_SSLMODE", "verify-full")
	connection := url.URL{
		Scheme:   "postgresql",
		User:     url.UserPassword(os.Getenv("POSTGRES_USER"), os.Getenv("POSTGRES_PASSWORD")),
		Host:     net.JoinHostPort(os.Getenv("POSTGRES_HOST"), strconv.Itoa(postgresPort)),
		Path:     "/" + os.Getenv("POSTGRES_DB"),
		RawQuery: url.Values{"sslmode": {sslmode}}.Encode(),
	}
	postgres, err := pgxpool.ParseConfig(connection.String())
	if err != nil {
		return nil, fmt.Errorf("configuración de PostgreSQL inválida")
	}
	return postgres, nil
}
