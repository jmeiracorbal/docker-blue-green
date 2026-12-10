# Ciclo de vida de los secretos

[Inicio](getting-started.md) · [Ciclo de despliegue](README.es.md) · [English](secrets.md)

Los secrets de GitHub autentican SSH y OCI. OpenBao almacena valores de aplicación e infraestructura. Son responsabilidades independientes: CI comprueba referencias y presencia de credenciales, nunca los valores de aplicación.

## 1. Repositorio local: declarar el contrato

Antes del commit, declarar la dirección HTTPS y los nombres para cada servicio:

```bash
bluegreen configure --openbao-url https://bao.example.com --env-file .env --env-service api
```

Seleccionar el archivo apropiado para cada servicio. Solo se leen nombres. El Compose generado elimina la dependencia del env_file local seleccionado y conserva las correspondencias explícitas, como POSTGRES_PASSWORD alimentado desde DB_PASSWORD. No modifica el Compose original ni el dotenv. Se puede utilizar una plantilla sin valores si no se necesita retirar un env_file del Compose. El aprovisionamiento integrado usa el mount KV v2 `kv`.

Ejemplo en `deploy/bluegreen.yml`:

```yaml
openbao:
  address: https://bao.example.com
  mount: kv
  secrets:
    - service: api
      name: database_password
      path: env/api
      field: DATABASE_PASSWORD
      environment: DATABASE_PASSWORD
```

El campo `environment` selecciona explícitamente una variable de entorno del contenedor. Sin él, la referencia se entrega como archivo de solo lectura. Las variables pueden pertenecer a la aplicación o a la infraestructura compartida; los archivos se entregan a servicios de aplicación.

Ejecutar `bluegreen config check`, commitear, abrir PR, configurar los secrets de GitHub y fusionar. Nunca versionar los valores dotenv, archivos de escritura ni credenciales productivas. Un proyecto sin referencias no consulta valores de OpenBao.

## 2. Servidor: aprovisionar OpenBao

Ejecutar el instalador de servidor como administrador. Elegir OpenBao gestionado (predeterminado) o externo. La dirección debe coincidir con la declarada localmente. El gestionado utiliza `--openbao-domain HOST`; el externo, `--external-openbao HTTPS_ORIGIN` y un archivo de token administrativo autorizado (`--admin-token-file FILE`). Ambos emplean las mismas identidades y proxy de ejecución.

El modo gestionado instala Raft persistente de nodo único en `/var/lib/bluegreen/openbao`, una red dedicada compartida solo con Edge y administración en loopback. El dominio DNS debe apuntar al servidor. Edge termina TLS y reenvía únicamente los endpoints de autenticación e importación mediante TLS verificado; no publica las API administrativas. DNS y emisión de certificados son prerrequisitos.

La primera inicialización necesita una ubicación de recuperación explícita (`--recovery-file FILE`) en un directorio propiedad de root con permisos 0700, fuera de los directorios gestionados. El archivo 0600 contiene cinco fragmentos Shamir (umbral de tres) y el token root inicial. Custodiarlos y distribuirlos offline de forma independiente. El motor no conserva el token root en su estado gestionado. Tras un reinicio, el administrador desbloquea expresamente:

```bash
sudo bluegreen server openbao unseal --recovery-file FILE
```

Raft de nodo único no proporciona alta disponibilidad. Proteger las copias y el almacenamiento. La renovación del certificado TLS interno es explícita. Una instancia externa requiere HTTPS confiable y permisos administrativos para crear o verificar el mount, políticas y AppRoles.

El instalador crea una identidad de lectura para el proxy y otra de escritura para la importación, ambas acotadas al proyecto. Instala el proxy y el temporizador. Genera un JSON de escritura en el directorio protegido junto al archivo de recuperación o token administrativo; `--writer-file FILE` especifica su ubicación. Transferir únicamente ese JSON al desarrollador por un canal seguro. Contiene las credenciales AppRole vinculadas al proyecto y su dirección, no el token root. Repetir la instalación conserva las identidades y rechaza configuraciones divergentes.

## 3. Repositorio local: sembrar valores

Después de fusionar la PR y preparar el servidor, conservar el JSON de escritura fuera de Git, propiedad del usuario y con permisos 0600.

```bash
BAO_WRITER_FILE="$HOME/.config/bluegreen/miapi-writer.json" bluegreen secrets import --env-file .env
```

El importador utiliza la dirección persistida, sin SSH ni CLI de OpenBao local. Se autentica, muestra nombres y destinos para confirmar, escribe mediante CAS de KV v2 y revoca el token temporal. También admite sesiones expresamente autorizadas mediante `BAO_TOKEN` o `BAO_TOKEN_PATH`; utilizar una única credencial. Para una CA privada, indicar el certificado confiable mediante `BAO_CACERT`. Los campos no declarados se rechazan antes de conectar. Repetir valores idénticos no crea versiones adicionales; cambiar valores requiere `--update`. Las escrituras en rutas de varios servicios no forman una transacción global. No se modifica ningún archivo versionado.

## 4. Release y ejecución

Publicar una GitHub Release desde main. El servidor comprueba que la dirección declarada coincide con su aprovisionamiento y resuelve los valores mediante el proxy de lectura y su socket Unix. Un valor ausente impide el despliegue. El motor crea overlays Compose y snapshots privados versionados, y entrega las variables a los contenedores declarados sin trasladarlas mediante GitHub Actions. La aplicación no necesita adaptarse para leer variables de entorno. Las referencias a archivos requieren soporte de lectura de `/run/secrets`.

Las variables son visibles para el proceso y los usuarios con acceso privilegiado a Docker. Restringir dicho acceso, proteger el almacenamiento y evitar imprimir la configuración de los contenedores. El .env del servidor conserva únicamente ajustes no sensibles del motor y de Compose.

Los cambios exclusivos de secretos de aplicación pueden reconciliarse sobre la versión activa sin reconstruir imágenes. Las credenciales de infraestructura compartida requieren un despliegue explícito para su modificación. La reconciliación automática no reinicia servicios persistentes. El rollback conserva el slot y snapshot de aplicación anteriores; no revierte infraestructura compartida, credenciales de bases de datos, esquema ni datos.

## 5. Operaciones y validación

- Local: `bluegreen secrets plan` enumera referencias sin leer valores.
- Servidor: `bluegreen secrets check` comprueba las referencias reales mediante el proxy.
- Servidor: `bluegreen secrets reconcile --project NAME --dir PATH` comprueba el contrato activo; el temporizador no sigue nuevas releases.
- Para referencias explícitas a archivos, `bluegreen secrets add --service SERVICE --name NAME --mount kv --path PATH --field FIELD`. Sus valores se provisionan en una interfaz autorizada de OpenBao. `secrets list` y `secrets fields` descubren únicamente nombres desde el servidor.
- Una AppRole provisionada de forma independiente puede configurarse explícitamente en el servidor mediante `sudo bluegreen secrets setup --project NAME`; configura el proxy, no todo el aprovisionamiento.

La validación de PR no prueba la conexión productiva ni los valores reales. Los workflows de aceptación e integración verifican aprovisionamiento, TLS, aislamiento, importación y entrega. La compatibilidad del proyecto real, migración de volúmenes, DNS y custodia deben verificarse en el entorno de destino.
