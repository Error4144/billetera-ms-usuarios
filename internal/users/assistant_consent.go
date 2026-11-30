package users

import (
	"context"
	"math"
	"time"

	"github.com/jackc/pgx/v5"
)

type AssistantConsent struct {
	Granted   bool
	Version   int64
	UpdatedAt *time.Time
}

func (s *Service) GetAssistantConsent(ctx context.Context, token string) (AssistantConsent, error) {
	var result AssistantConsent
	_, err := s.withSession(ctx, token, func(tx pgx.Tx, session Session) error {
		return tx.QueryRow(ctx, `SELECT asistente_consentimiento, asistente_consentimiento_version,
            asistente_consentimiento_actualizado_en FROM preferencias_usuario WHERE usuario_id=$1`, session.UserID).
			Scan(&result.Granted, &result.Version, &result.UpdatedAt)
	})
	return result, err
}

func (s *Service) SetAssistantConsent(ctx context.Context, token string, granted bool, expected int64) (AssistantConsent, error) {
	if expected < 0 {
		return AssistantConsent{}, ErrInvalid
	}
	var result AssistantConsent
	_, err := s.withSession(ctx, token, func(tx pgx.Tx, session Session) error {
		err := tx.QueryRow(ctx, `SELECT asistente_consentimiento, asistente_consentimiento_version,
            asistente_consentimiento_actualizado_en FROM preferencias_usuario WHERE usuario_id=$1 FOR UPDATE`, session.UserID).
			Scan(&result.Granted, &result.Version, &result.UpdatedAt)
		if err != nil {
			return err
		}
		if result.Version != expected {
			return ErrConflict
		}
		if result.Granted == granted {
			return nil
		}
		if result.Version == math.MaxInt64 {
			return ErrConflict
		}
		return tx.QueryRow(ctx, `UPDATE preferencias_usuario SET asistente_consentimiento=$2,
            asistente_consentimiento_version=asistente_consentimiento_version+1,
            asistente_consentimiento_actualizado_en=clock_timestamp() WHERE usuario_id=$1
            RETURNING asistente_consentimiento, asistente_consentimiento_version,
            asistente_consentimiento_actualizado_en`, session.UserID, granted).
			Scan(&result.Granted, &result.Version, &result.UpdatedAt)
	})
	return result, err
}
