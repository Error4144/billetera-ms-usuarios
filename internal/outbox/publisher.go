// Package outbox dispatches committed local events with at-least-once delivery.
package outbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const Topic = "billetera.usuarios.eventos.v1"

type Envelope struct {
	EventID       string          `json:"eventoId"`
	Type          string          `json:"tipo"`
	SchemaVersion int             `json:"versionEsquema"`
	OccurredAt    string          `json:"ocurridoEn"`
	UserID        string          `json:"usuarioId"`
	AggregateType string          `json:"agregadoTipo"`
	AggregateID   string          `json:"agregadoId"`
	CorrelationID string          `json:"correlacionId"`
	Data          json.RawMessage `json:"datos"`
}

// Sender returns nil only after broker acknowledgement. The caller never
// mutates or reuses payload storage, including after an uncertain timeout.
type Sender interface {
	Send(context.Context, string, []byte) error
}

type Publisher struct {
	pool    *pgxpool.Pool
	sender  Sender
	timeout time.Duration
}

func New(pool *pgxpool.Pool, sender Sender, timeout time.Duration) *Publisher {
	return &Publisher{pool: pool, sender: sender, timeout: timeout}
}

// RetryDelay grows from 1s to a maximum of 5min; pending events are never discarded.
func RetryDelay(previousFailures int) time.Duration {
	if previousFailures < 0 {
		previousFailures = 0
	}
	if previousFailures > 9 {
		previousFailures = 9
	}
	delay := time.Second * time.Duration(1<<previousFailures)
	if delay > 5*time.Minute {
		return 5 * time.Minute
	}
	return delay
}

func valid(envelope Envelope) bool {
	if envelope.SchemaVersion != 1 || envelope.AggregateType != "Usuario" || envelope.UserID != envelope.AggregateID {
		return false
	}
	var data map[string]json.RawMessage
	if json.Unmarshal(envelope.Data, &data) != nil || data == nil {
		return false
	}
	switch envelope.Type {
	case "UsuarioRegistrado":
		return len(data) == 0
	case "PreferenciasActualizadas":
		var version string
		var changed bool
		if len(data) != 2 || json.Unmarshal(data["versionPreferencias"], &version) != nil || string(data["zonaHorariaCambio"]) == "null" || json.Unmarshal(data["zonaHorariaCambio"], &changed) != nil {
			return false
		}
		number, err := strconv.ParseInt(version, 10, 64)
		return err == nil && number > 0 && strconv.FormatInt(number, 10) == version
	default:
		return false
	}
}

// DispatchOne holds only one outbox row lock during a bounded synchronous send.
// Earlier pending rows block later rows for the same owner, even during backoff;
// rows for other owners remain eligible. This is database order, not a promise
// of domain version order: consumers must still compare preference versions.
func (p *Publisher) DispatchOne(ctx context.Context) (bool, error) {
	transaction, cancel := context.WithTimeout(ctx, p.timeout+5*time.Second)
	defer cancel()
	tx, err := p.pool.Begin(transaction)
	if err != nil {
		return false, err
	}
	defer func() {
		cleanup, done := context.WithTimeout(context.Background(), 2*time.Second)
		defer done()
		_ = tx.Rollback(cleanup)
	}()
	var event Envelope
	var occurred time.Time
	var failures int
	err = tx.QueryRow(transaction, `SELECT o.evento_id::text,o.usuario_id::text,o.tipo,o.version_esquema,
 o.ocurrido_en,o.agregado_tipo,o.agregado_id::text,o.correlacion_id::text,o.datos,o.intentos
 FROM outbox_eventos o
 WHERE o.publicado_en IS NULL AND o.proximo_intento_en <= clock_timestamp()
 AND NOT EXISTS (SELECT 1 FROM outbox_eventos older WHERE older.usuario_id=o.usuario_id
   AND older.publicado_en IS NULL AND (older.ocurrido_en,older.evento_id) < (o.ocurrido_en,o.evento_id))
 ORDER BY o.ocurrido_en,o.evento_id LIMIT 1 FOR UPDATE OF o SKIP LOCKED`).Scan(
		&event.EventID, &event.UserID, &event.Type, &event.SchemaVersion, &occurred, &event.AggregateType,
		&event.AggregateID, &event.CorrelationID, &event.Data, &failures)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	event.OccurredAt = occurred.UTC().Format(time.RFC3339Nano)
	var delivery error
	if !valid(event) {
		delivery = errors.New("unsupported event contract")
	} else {
		payload, err := json.Marshal(event)
		if err != nil {
			return true, err
		}
		send, finish := context.WithTimeout(transaction, p.timeout)
		delivery = p.sender.Send(send, event.UserID, payload)
		finish()
	}
	if delivery == nil {
		_, err = tx.Exec(transaction, `UPDATE outbox_eventos SET publicado_en=GREATEST(clock_timestamp(),ocurrido_en)
 WHERE evento_id=$1`, event.EventID)
	} else {
		_, err = tx.Exec(transaction, `UPDATE outbox_eventos SET intentos=LEAST(intentos::bigint+1,2147483647)::integer,
 proximo_intento_en=clock_timestamp()+($2::bigint * interval '1 millisecond') WHERE evento_id=$1`,
			event.EventID, RetryDelay(failures).Milliseconds())
	}
	if err != nil {
		return true, err
	}
	if err = tx.Commit(transaction); err != nil {
		return true, err
	}
	if delivery != nil {
		// Do not log payloads, provider errors, connection strings or credentials.
		slog.Warn("outbox publication pending", "event_id", event.EventID, "retry_in", RetryDelay(failures).String())
		return true, fmt.Errorf("outbox event %s remains pending", event.EventID)
	}
	slog.Info("outbox published", "event_id", event.EventID, "type", event.Type)
	return true, nil
}

// Run retries database errors and broker outages independently of identity RPCs.
func (p *Publisher) Run(ctx context.Context, interval time.Duration) {
	for ctx.Err() == nil {
		worked, err := p.DispatchOne(ctx)
		if err == nil && worked {
			continue
		}
		if err != nil && ctx.Err() == nil {
			slog.Warn("outbox dispatch deferred")
		}
		timer := time.NewTimer(interval)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}
