-- Supports head-of-line selection per owner without scanning the full outbox.
CREATE INDEX outbox_propietario_pendiente_idx
 ON outbox_eventos(usuario_id,ocurrido_en,evento_id) WHERE publicado_en IS NULL;
