# Publicador de eventos de Usuarios

Primera parte de la integración Kafka del encargo 13-C, 29 de noviembre de 2026.
Registro y cambios efectivos de preferencias ya guardaban su evento en la misma
transacción del cambio. Ahora ms-usuarios también ejecuta un worker que publica
esas filas pendientes. Login, logout y edición del nombre no agregan estos eventos.

## Contrato y garantías

Tópico predeterminado: billetera.usuarios.eventos.v1; clave UTF-8: usuarioId.
Tipos: UsuarioRegistrado y PreferenciasActualizadas. El sobre conserva eventoId,
correlacionId, ocurridoEn UTC, agregado y datos de la fila original. No se consulta
el perfil actual para reconstruir un evento antiguo. Versiones int64 se mantienen
como cadenas. Ver [esquema y ejemplos](../contracts/events/README.md).

Se usa kafka-go con envío síncrono, RequiredAcks=RequireAll, una solicitud por
evento y creación automática de tópicos desactivada. El éxito del envío permite
marcar publicado_en y confirmar la transacción PostgreSQL. El publicador no borra
eventos, contraseñas, sesiones ni datos de negocio.

Si falla el envío, conserva publicado_en NULL, aumenta intentos y programa
proximo_intento_en: 1s, 2s, 4s, etc., con máximo 5min. No hay límite que descarte
pendientes. Una caída o error PostgreSQL antes del commit deja la fila pendiente.
Si Kafka recibió un evento pero se perdió la confirmación o falló el marcado,
puede recibirse nuevamente con el mismo eventoId: entrega al menos una vez.
El consumidor deberá tener inbox/deduplicación; no se promete exactamente una vez.

FOR UPDATE SKIP LOCKED impide que dos workers tomen la misma fila a la vez.
Un pendiente anterior del mismo usuario bloquea a los posteriores de ese usuario,
incluso durante backoff; otros propietarios pueden continuar. El orden de selección
es ocurrido_en/evento_id, no una secuencia de versiones del dominio. Un consumidor
de preferencias siempre debe conservar la versión mayor y manejar eventos atrasados.
La migración 000003 añade un índice para esta selección sin cambiar filas existentes.

El envío tiene timeout; solo se mantiene bloqueada una fila outbox, en una conexión
del pool, durante ese intento. Registro/login y el servidor gRPC siguen independientes
de Kafka. Al detener Usuarios se cancela el worker antes de cerrar el pool y el writer.
La salud gRPC comprueba Usuarios/PostgreSQL; no indica que la cola esté vacía.

## Configuración

| Variable | Predeterminado | Uso |
| --- | --- | --- |
| KAFKA_BROKERS | Obligatoria | Direcciones separadas por comas. |
| KAFKA_USUARIOS_TOPIC | billetera.usuarios.eventos.v1 | Tópico existente. |
| OUTBOX_ENABLED | true | Desactivar temporalmente sin perder pendientes. |
| OUTBOX_POLL_INTERVAL | 1s | Pausa cuando no hay trabajo o hay error; 100ms..1m. |
| OUTBOX_PUBLISH_TIMEOUT | 5s | Límite por intento; 1s..30s. |

El Compose conjunto levanta Apache Kafka 4.3.2 en KRaft, almacenamiento propio y
un inicializador idempotente del tópico con tres particiones. Kafka no expone
puertos al host: broker interno kafka:9092. El único broker local usa réplica 1;
RequireAll no equivale a tolerancia de pérdida de ese único nodo. PLAINTEXT se
limita a esta red de desarrollo; este adaptador no implementa SASL/TLS de Kafka.
Cambiar el número de particiones después puede cambiar la asignación por clave.

## Aplicar al entorno existente

Desde Usuarios, con sus certificados/.env ya preparados según la guía conjunta:

```powershell
docker --context desktop-linux compose -f compose.dev.yaml build ms-usuarios
docker --context desktop-linux compose -f compose.dev.yaml up -d --wait postgres kafka
docker --context desktop-linux compose -f compose.dev.yaml run --rm kafka-init
docker --context desktop-linux compose -f compose.dev.yaml run --rm --no-deps --entrypoint /migrate ms-usuarios
docker --context desktop-linux compose -f compose.dev.yaml up -d ms-usuarios
```

Aplicar la tercera migración antes de recrear el servidor nuevo. Las anteriores
conservan sus checksums. No borrar volúmenes para adoptar la nueva versión.
Si hay inspección HTTPS, construir la imagen antes con una CA pública de build:

```powershell
docker --context desktop-linux build --secret id=build_ca,src=/ruta/ca-publica.pem -t billetera-ms-usuarios:local .
```

La CA debe ser PEM y ser una autoridad ya confiada por el equipo. Se añade solo
al builder/pruebas mediante BuildKit; la imagen final scratch no hereda el almacén.
No desactivar TLS ni compartir claves privadas para resolver la descarga de Go.

## Prueba aislada y observación

```powershell
powershell -NoProfile -ExecutionPolicy Bypass -File scripts/test-outbox.ps1
```

Si la red requiere la CA anterior, añadir -BuildCaFile /ruta/ca-publica.pem.
El script levanta otra base y otro Kafka sin puertos publicados, ejecuta pruebas
Go y detiene/reinicia exclusivamente ese broker de prueba. Registra un usuario y
cambia sus preferencias mientras está detenido; comprueba pendientes, recuperación
y lectura de ambos eventos en Kafka, con sus IDs y sin datos privados.
También prueba concurrencia, backoff, payload original, rechazo de campos privados
y reenvío del mismo evento cuando Kafka confirma pero falla el marcado PostgreSQL.

Validación realizada: suite Go completa y go vet aprobados; el caso de Kafka
real pasó con broker detenido/reiniciado y ambos eventos recibidos. En el entorno
conjunto también pasó scripts/integration/test-users-kafka.mjs del BFF: registro
y cambio de preferencias por GraphQL, worker del servidor y lectura real del
broker. Se limpiaron las cuentas/esquemas propios y la infraestructura aislada.
El broker persistente de desarrollo queda levantado para la siguiente etapa.
No ejecutarlo dos veces simultáneamente: usa un nombre fijo para su Compose.

Los informes quedan en .test-results/outbox/UUID (coverage.out y tests.log).
Se eliminan el contenedor de pruebas y los recursos de ese Compose; se preservan
los informes. Las pruebas normales sin OUTBOX_TEST_KAFKA_BROKER omiten el caso
de broker real; el script exige que también se haya ejercitado su reinicio.

Para observar la cola en desarrollo (ajustar el rol/base a .env):

```powershell
docker --context desktop-linux compose -f compose.dev.yaml exec -T postgres psql -U app_usuarios -d billetera_usuarios -c "SELECT tipo,count(*) FILTER (WHERE publicado_en IS NULL) AS pendientes,count(*) FILTER (WHERE publicado_en IS NOT NULL) AS publicados FROM outbox_eventos GROUP BY tipo;"
docker --context desktop-linux compose -f compose.dev.yaml logs --tail 30 ms-usuarios
```

Los logs solo incluyen IDs de evento, tipo y demora de reintento. No imprimen
payloads, tokens, correo ni errores de proveedor con datos de conexión. Eventos
con contrato desconocido o datos privados permanecen pendientes y bloquean los
siguientes de su propietario: corregir el productor/contrato con el equipo; no
borrar filas ni marcarlas publicadas para ocultar el problema. Las extensiones
de datos requieren ampliar de forma coordinada la lista permitida del publicador.

## Próximo paso

El consumidor de Usuarios en Notificaciones ya está implementado con inbox,
defaults y máxima versión de preferencias. El registro no crea avisos de bienvenida.
El siguiente paso es acordar y conectar observaciones financieras con Transacciones.
Ver [consumo implementado](../../billetera-ms-notificaciones/docs/CONSUMO_USUARIOS.md).

Referencia del cliente: [documentación oficial kafka-go](https://github.com/segmentio/kafka-go).
