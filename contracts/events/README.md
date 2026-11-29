# Eventos de Usuarios v1: contrato del publicador

Estado al 29 de noviembre de 2026: publicación Kafka implementada, basada en la
outbox y el catálogo original. Los consumidores de otros servicios siguen pendientes.
Ver [publicación y pruebas](../../docs/PUBLICACION_KAFKA.md).

Esquema: [usuarios.v1.schema.json](usuarios.v1.schema.json). Ejemplos:
[UsuarioRegistrado](examples/usuario-registrado.json) y
[PreferenciasActualizadas](examples/preferencias-actualizadas.json).

Se proponen los nombres ya guardados por Usuarios, sin publicar además aliases
user.*. Tópico billetera.usuarios.eventos.v1; clave usuarioId; consumidores
Transacciones y Notificaciones. Confirmar compatibilidad si otro compañero ya
publica o consume un contrato diferente.

| Campo JSON | Campo o fuente de outbox |
| --- | --- |
| eventoId | evento_id; conservarlo en cada reintento. |
| tipo | tipo; UsuarioRegistrado o PreferenciasActualizadas. |
| versionEsquema | version_esquema como número entero. |
| ocurridoEn | ocurrido_en en UTC/RFC 3339. |
| usuarioId | usuario_id. |
| agregadoTipo | agregado_tipo = Usuario. |
| agregadoId | agregado_id = usuario_id. |
| correlacionId | correlacion_id original. |
| datos | Objeto JSON ya persistido, sin reconstruirlo desde el estado actual. |

UsuarioRegistrado usa datos {}. PreferenciasActualizadas incluye
versionPreferencias como cadena decimal positiva y zonaHorariaCambio booleano.
Esos eventos no contienen nombre, correo, contraseña, token ni la zona horaria
actual. Notificaciones no puede deducir la zona a partir de un booleano; debe
recibir una observación financiera vigente por los canales acordados.

El esquema tolera campos opcionales compatibles. La igualdad de IDs, límites
int64 de las cadenas, procedencia autorizada y ausencia de datos sensibles deben
validarse además en el publicador/consumidor. Los ejemplos usan IDs ficticios.

El publicador selecciona pendientes con control de concurrencia, envía el
sobre por Kafka y marca publicado_en solo después de confirmación. Si falla el
envío, mantener el evento pendiente con reintento. Si falla el marcado después
del envío, reenviar el mismo eventoId; el consumidor debe deduplicar. No anunciar
entrega exactamente una vez ni borrar pendientes para resolver un fallo.

El emisor permite solo los campos actuales de esos dos tipos para impedir datos
privados en Kafka. Los consumidores pueden tolerar extensiones opcionales del
esquema; agregar campos nuevos al productor requiere ampliar su validación de
forma coordinada. Una fila desconocida se conserva y reintenta, no se publica
sin revisión ni se descarta automáticamente.

Las reglas de Notificaciones y los puntos a coordinar están en
[CONTRATO_MINIMO](../../../billetera-ms-notificaciones/docs/CONTRATO_MINIMO.md).
