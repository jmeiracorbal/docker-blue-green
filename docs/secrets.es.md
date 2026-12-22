# Ciclo de vida de los secretos

[Inicio](getting-started.md) · [Ciclo de despliegue](README.es.md) · [English](secrets.md)

Los secrets de GitHub autentican SSH y OCI. OpenBao almacena valores de aplicación e infraestructura. Son responsabilidades independientes: CI comprueba referencias y presencia de credenciales, nunca los valores de aplicación.

## 1. Servidor: aprovisionar infraestructura e invitar

Ejecutar el instalador de servidor antes de registrar proyectos. OpenBao gestionado requiere DNS y TLS confiable; el modo externo utiliza una instancia HTTPS existente. El almacenamiento gestionado Raft de nodo único, en `/var/lib/bluegreen/openbao`, no proporciona alta disponibilidad.

El administrador designa un archivo de recuperación protegido (directorio root 0700, archivo 0600) con cinco fragmentos Shamir, umbral tres y token root inicial, o un archivo de token administrativo para una instancia existente. El motor no conserva el token administrativo. Custodiar el material offline y proteger las copias. Después de un reinicio que selle OpenBao, desbloquear expresamente con `sudo bluegreen server openbao unseal --recovery-file FILE`.

```bash
sudo bluegreen server invite miapi
```

El servidor prepara el proyecto, la identidad de lectura, el proxy y el temporizador, y emite una credencial de escritura individual mediante Response Wrapping de OpenBao. El código de conexión caduca en 15 minutos y es de un solo uso. Transferirlo por un canal seguro; no se exporta ningún JSON de escritura. El material administrativo debe estar disponible al emitir invitaciones.

## 2. Repositorio local: declarar el contrato

```bash
bluegreen init
bluegreen configure
```

Seleccionar el archivo dotenv y el servicio y pegar el código cuando se solicite. Para configuración explícita, utilizar `bluegreen configure --connect --env-file .env --env-service api` con el código por stdin. El cliente valida HTTPS y la ruta de emisión, consume el código, comprueba la autenticación y guarda su credencial protegida fuera de Git. La dirección del backend procede del servidor y permanece en la conexión local protegida; se versionan únicamente el identificador estable de vinculación, los nombres y las referencias.

El Compose generado elimina la dependencia del env_file local seleccionado y conserva las correspondencias explícitas. Las referencias con `environment` se entregan como variables; las demás, como archivos de solo lectura bajo /run/secrets. Ejecutar `bluegreen config check`, commitear, abrir PR, configurar los secrets de GitHub y fusionar.

## 3. Repositorio local: sembrar valores

```bash
bluegreen secrets import --env-file .env
```

El cliente utiliza la conexión guardada, se autentica automáticamente, confirma nombres, escribe mediante CAS de KV v2 y revoca el token temporal. Para certificados privados, establecer la confianza TLS del sistema operativo. Los campos no declarados se rechazan antes de conectar. Repetir valores idénticos no crea versiones adicionales; cambiar valores requiere `--update`. Las escrituras de varios servicios no forman una transacción global. No se modifica ningún archivo versionado.

### Reconfiguración

El administrador utiliza `sudo bluegreen server configure` para reconciliar el servidor completo. Cambiar el hostname gestionado conserva la instancia OpenBao, identidades, versiones KV y contratos inmutables. El desarrollador obtiene una nueva invitación y ejecuta `bluegreen configure --connect` para actualizar la conexión local. El hostname anterior deja de publicarse; no se mantiene como mecanismo alternativo. La operación valida DNS, TLS y el backend antes de consolidar el cambio.

## 4. Release y ejecución

Publicar una GitHub Release desde main. El servidor comprueba que el identificador estable de vinculación coincide con el aprovisionamiento y resuelve los valores mediante el proxy de lectura y su socket Unix. Un valor ausente impide el despliegue. El motor crea overlays Compose y snapshots privados versionados, y entrega las variables a los contenedores declarados sin trasladarlas mediante GitHub Actions. La aplicación no necesita adaptarse para leer variables de entorno. Las referencias a archivos requieren soporte de lectura de `/run/secrets`.

Las variables son visibles para el proceso y los usuarios con acceso privilegiado a Docker. Restringir dicho acceso, proteger el almacenamiento y evitar imprimir la configuración de los contenedores. El .env del servidor conserva únicamente ajustes no sensibles del motor y de Compose.

Los cambios exclusivos de secretos de aplicación pueden reconciliarse sobre la versión activa sin reconstruir imágenes. Las credenciales de infraestructura compartida requieren un despliegue explícito para su modificación. La reconciliación automática no reinicia servicios persistentes. El rollback conserva el slot y snapshot de aplicación anteriores; no revierte infraestructura compartida, credenciales de bases de datos, esquema ni datos.

## 5. Operaciones y validación

- Local: `bluegreen secrets plan` enumera referencias sin leer valores.
- Servidor: `bluegreen secrets check` comprueba las referencias reales mediante el proxy.
- Servidor: `bluegreen secrets reconcile --project NAME --dir PATH --env-file FILE` comprueba el contrato activo; el temporizador no sigue nuevas releases.
- Para referencias explícitas a archivos, `bluegreen secrets add --service SERVICE --name NAME --path PATH --field FIELD`. Sus valores se provisionan en una interfaz autorizada de OpenBao. `secrets list` y `secrets fields` descubren únicamente nombres desde el servidor.

La validación de PR no prueba la conexión productiva ni los valores reales. Los workflows de aceptación e integración verifican aprovisionamiento, TLS, aislamiento, importación y entrega. La compatibilidad del proyecto real, migración de volúmenes, DNS y custodia deben verificarse en el entorno de destino.
