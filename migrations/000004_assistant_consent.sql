ALTER TABLE preferencias_usuario
 ADD COLUMN asistente_consentimiento BOOLEAN NOT NULL DEFAULT false,
 ADD COLUMN asistente_consentimiento_version BIGINT NOT NULL DEFAULT 0,
 ADD COLUMN asistente_consentimiento_actualizado_en TIMESTAMPTZ,
 ADD CONSTRAINT preferencias_asistente_consentimiento CHECK (
  (asistente_consentimiento_version = 0 AND NOT asistente_consentimiento AND asistente_consentimiento_actualizado_en IS NULL)
  OR (asistente_consentimiento_version > 0 AND asistente_consentimiento_actualizado_en IS NOT NULL)
 );
