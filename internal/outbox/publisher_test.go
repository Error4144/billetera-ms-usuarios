package outbox

import (
	"encoding/json"
	"testing"
	"time"
)

func TestContractsAndBackoff(t *testing.T) {
	e := Envelope{UserID: "owner", AggregateID: "owner", AggregateType: "Usuario", SchemaVersion: 1, Type: "UsuarioRegistrado", Data: json.RawMessage(`{}`)}
	if !valid(e) {
		t.Fatal("registration rejected")
	}
	for _, data := range []string{`{"email":"private@example.test"}`, `null`, `[]`} {
		e.Data = json.RawMessage(data)
		if valid(e) {
			t.Fatal("private or malformed registration accepted")
		}
	}
	e.Type = "PreferenciasActualizadas"
	e.Data = json.RawMessage(`{"versionPreferencias":"9007199254740993","zonaHorariaCambio":false}`)
	if !valid(e) {
		t.Fatal("exact int64 version rejected")
	}
	for _, data := range []string{`{"versionPreferencias":"01","zonaHorariaCambio":false}`, `{"versionPreferencias":"9223372036854775808","zonaHorariaCambio":true}`, `{"versionPreferencias":"2","zonaHorariaCambio":null}`, `{"versionPreferencias":"2","zonaHorariaCambio":true,"token":"secret"}`} {
		e.Data = json.RawMessage(data)
		if valid(e) {
			t.Fatal("invalid preferences accepted")
		}
	}
	if RetryDelay(0) != time.Second || RetryDelay(1) != 2*time.Second || RetryDelay(30) != 5*time.Minute {
		t.Fatal("invalid retry bounds")
	}
}
