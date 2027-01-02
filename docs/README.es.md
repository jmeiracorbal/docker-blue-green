# Integración en proyectos y ciclo de despliegue

[README principal](../README.md) · [Guía práctica (inglés)](getting-started.md) · [English](README.md) · **Español** · [Ciclo de secretos](secrets.es.md) · [Edge compartido](edge.md)

Esta guía describe el flujo **implementado** para incorporar una aplicación Docker Compose a `docker-blue-green`: inicialización, validación en CI, publicación de imágenes OCI, despliegue remoto opcional, conmutación de rutas en Edge y rollback. Que una PR pase las comprobaciones de GitHub Actions **no demuestra** que los contenedores hayan arrancado ni que el despliegue de producción funcione.

## 1. Requisitos y responsabilidades

El desarrollador necesita Git, Bash, curl y Docker Compose v2 para importar proyectos existentes. Go solo es necesario para compilar desde código fuente.

El servidor de despliegue debe utilizar Linux AMD64 o ARM64, Docker Engine local, Docker Compose v2 y systemd. El instalador implementa actualmente Debian 12/13 y Ubuntu 22.04/24.04/26.04; Ubuntu 24.04 dispone de una matriz de aceptación nativa. macOS y Windows mediante WSL se admiten exclusivamente como clientes; no son servidores de despliegue. Consulta la [matriz de compatibilidad](installation.md#supported-platforms) para distinguir la cobertura validada de las distribuciones previstas. El [instalador en una línea](../README.md#installation) distingue explícitamente `--client` y `--server`, y selecciona la última release estable por defecto, la última prerelease publicada con `--canary` o una etiqueta exacta con `--version TAG`.

La validación de una PR no configura el servidor Docker ni instala OpenBao. Si el host ya utiliza un Caddy ajeno que ocupa 80/443, hay que migrar su propiedad y sus rutas de forma controlada: el motor no lo adopta automáticamente.

## 2. Inicializar una aplicación existente

Ejemplo de Compose original con una API y PostgreSQL:

```yaml
services:
  api:
    build: .
    ports:
      - "8080:8080"
  postgres:
    image: postgres:17
    volumes:
      - postgres_data:/var/lib/postgresql/data

volumes:
  postgres_data:
```

Selecciona la misma release del motor que utiliza el servidor. Instala el CLI en Linux, macOS o WSL como usuario normal, sin sudo. El instalador no modifica el servidor ni el repositorio. Añade `$HOME/.local/bin` al PATH de tu shell si no lo está. Para una beta añade `--canary` (requiere jq) o selecciona una etiqueta exacta con `--version TAG`.

```bash
curl -fsSL https://raw.githubusercontent.com/jmeiracorbal/docker-blue-green/main/installer.sh | bash -s -- --client
bluegreen init
```

El CLI descubre el Compose y solicita clasificar los servicios. En este ejemplo, `api` es aplicación versionada y `postgres` es infraestructura persistente. En modo no interactivo:

```bash
bluegreen init --dir . --app api --infrastructure postgres
```

Archivos generados:

```text
deploy/
├── bluegreen.yml
├── compose.yml
└── infrastructure/
    └── compose.yml
.github/
├── blue-green.env
└── workflows/
    ├── blue-green.yml
    └── release.yml
.env.example
```

`infrastructure/compose.yml` solo aparece cuando existen servicios persistentes. El código fuente y el Compose original no se reescriben. El inicializador **no arranca contenedores** y rechaza sobrescribir archivos generados que hayan sido personalizados.

Un servicio compartido con `build` en tu Compose lo clasifica `init` como infraestructura y genera el resto: el motor construye, versiona y despliega esa imagen con cada release, igual que una de aplicación. Las reglas de contexto son las mismas (rutas locales del repositorio y sin `build.args`) y `init` las reescribe relativas a `deploy/infrastructure/`. La infraestructura arranca solo con imágenes publicadas; en el servidor no se construye nada. Compose resuelve las etiquetas externas a digests inmutables antes de descargar. Todas las imágenes se adquieren mediante la misma transacción de descarga con la política explícita `missing` y quedan incluidas en el inventario de retención de la generación. El arranque utiliza `--no-build --pull never`. Un servicio de infraestructura es persistente por defecto, incluso si participa en un hook. Un servicio que debe ejecutarse únicamente como tarea se declara expresamente en `lifecycle.one_off_services` y en una operación del lifecycle, con su imagen inmutable. El motor lo excluye del arranque persistente y ejecuta sus operaciones en las etapas declaradas. Utiliza el mismo mantenimiento verificado para retirar contenedores obsoletos antes de ejecutar tareas y después de confirmar el despliegue. Rechaza reclasificar un servicio persistente como tarea mientras alguno de los slots retenidos lo requiera. Ningún servicio puede depender de una tarea puntual mediante dependencias de arranque de Compose ni exponerla por ingress persistente. Al actualizar un contrato versión 1 con hooks de infraestructura, revisar la modalidad, establecer `version: 2` y declarar las tareas puntuales antes de ejecutar `bluegreen configure`. Si el paso falla, el despliegue se aborta sin cambiar el enrutado.

## 3. Configurar el contrato declarativo

El desarrollador completa la configuración guiada:

```bash
bluegreen configure
bluegreen config check
bluegreen secrets plan
```

La misma configuración admite parámetros explícitos:

```bash
bluegreen configure \
  --project miapi \
  --host api.example.com \
  --service api \
  --port 8080 \
  --registry-host ghcr.io \
  --registry-repository empresa/miapi \
  --registry-username empresa \
  --ci-runner-labels self-hosted,linux,x64,build
```

La identidad del proyecto, el registro OCI, los hooks, el destino SSH opcional y las referencias de OpenBao se guardan en `deploy/bluegreen.yml`. Las rutas públicas se declaran **únicamente** en `deploy/compose.yml` mediante `x-bluegreen.ingress`:

```yaml
x-bluegreen:
  ingress:
    - host: api.example.com
      service: api
      port: 8080
```

El Compose generado conecta la API a `DEPLOY_NETWORK`, una red Docker externa, mediante un alias dependiente del slot (`${PROJECT_NAME}-${DEPLOYMENT_SLOT}-api`). Un servicio persistente expuesto expresamente debe declarar `shared: true` y su alias de infraestructura estable. Las bases de datos y colas **no se exponen automáticamente**.

Para el despliegue SSH se utilizan los parámetros `--deploy-host`, `--deploy-user`, `--deploy-port` y `--deploy-known-hosts` de `bluegreen configure`. La clave de `known_hosts` es la **clave pública** SSH del servidor verificada previamente; la clave privada no se añade al repositorio.

Las releases nuevas utilizan el contrato `version: 2`. Ejecuta `bluegreen configure` con el cliente actualizado para validar y actualizar el proyecto y las referencias de sus workflows gestionados. Los servicios de infraestructura construidos deben declarar su variable de imagen de release. Un bundle histórico de versión 1 no se modifica ni se admite como release nueva. El despliegue local y el remoto exigen las mismas reglas de admisión.

## 4. Preparar GitHub y los secrets del repositorio

`bluegreen init` genera automáticamente los workflows `.github/workflows/blue-green.yml` y `.github/workflows/release.yml`, además de `.github/blue-green.env` con **valores ficticios que no son credenciales**. Estos archivos se revisan y versionan junto con el contrato.

Si está habilitado el despliegue remoto, deben existir los siguientes **secrets del repositorio GitHub**, configurados en *Settings → Secrets and variables → Actions*:

| Secret | Función |
| --- | --- |
| `SERVER_SSH_PRIVATE_KEY` | Identidad SSH del servidor de destino |
| `OCI_REGISTRY_PULL_USERNAME` | Usuario con permisos de lectura del registro OCI |
| `OCI_REGISTRY_PULL_TOKEN` | Token de lectura del registro OCI |

El control generado actualmente exige los tres cuando el despliegue remoto está activado. `GITHUB_TOKEN` es automático de GitHub para publicar en GHCR: **no hay que crearlo manualmente**. La validación comprueba que los secrets tienen contenido, no que las credenciales puedan autenticarse realmente.

Para bloquear una fusión por un error, el responsable del repositorio debe configurar en *Settings → Rules → Rulesets* (o en la protección de rama) el check **`blue-green` como obligatorio**. Crear el YAML, por sí solo, no activa la protección.

**OpenBao es independiente de los secrets de GitHub.** En la PR se validan las referencias declaradas, pero no se leen ni siembran valores KV reales. La disponibilidad de estos se comprueba en el servidor confiable con `bluegreen secrets check`.

### Submódulos de Git

Si un contexto de build está en un submódulo de Git, define `submodules: true` en las llamadas a `validate-consumer.yml`, `publish-images.yml` y `deploy-remote.yml`. Los submódulos anidados no se descargan. Si el submódulo es privado, pasa un secret `GIT_SUBMODULE_PULL_TOKEN` con lectura sobre el proyecto y sobre el repositorio del submódulo.

### Secretos de aplicación opcionales mediante OpenBao

El instalador provisiona OpenBao gestionado por defecto o integra una instancia externa. El consumo de secretos de aplicación es opcional. Primero se provisiona el servidor; el administrador invita al proyecto, el desarrollador vincula y declara los nombres antes de la PR, y siembra los valores desde local después de fusionar. La [guía de inicio](getting-started.md) y el [ciclo de vida de los secretos](secrets.es.md) describen el flujo, entrega por entorno o archivos, rotación y rollback. Los secrets de GitHub se gestionan por separado.

### Selección declarativa de runners de CI

Las etiquetas del runner se declaran en el contrato único `deploy/bluegreen.yml`, sin asociarlas a una aplicación ni a un proveedor:

```yaml
ci:
  runner_labels:
    - self-hosted
    - linux
    - x64
    - build
```

El comando `bluegreen configure --ci-runner-labels self-hosted,linux,x64,build` guarda la misma configuración. `bluegreen config check` rechaza etiquetas vacías, malformadas o duplicadas, y `bluegreen config export` publica la selección no sensible. Si no existe la sección `ci`, los workflows generados mantienen el comportamiento actual.

Los workflows reutilizables aceptan `runner_labels_json` como array JSON. `bluegreen init --ci-runner-labels ...` genera el contrato y los workflows con el runner configurado; `bluegreen configure --ci-runner-labels ...` actualiza automáticamente `release.yml` y `blue-green.yml` cuando pertenecen al motor. Se seleccionan los cinco jobs, incluidos los de comprobación de secretos y control final, y se actualizan todas las referencias del motor al commit del ejecutable instalado, incluso si no hay runners personalizados. Se conservan los jobs y campos ajenos; un workflow no gestionado o modificado concurrentemente provoca un error en vez de sobrescribirse. Si no existe `ci`, se conserva el comportamiento actual. La actualización es idempotente.

Los runners propios persistentes solo deben ejecutar código de confianza y disponer de Go, Docker Compose, Git, SSH y herramientas para construir imágenes OCI.

## 5. Qué ocurre al abrir una pull request

```mermaid
flowchart TD
    A[El desarrollador abre la PR] --> B[Validar estructura, rutas y Compose]
    A --> C[Comprobar secrets del repositorio GitHub]
    B --> D{Check blue-green}
    C --> D
    D -->|Correcto| E[Fusión permitida por la protección de rama]
    D -->|Fallo u omisión| F[Fusión bloqueada por la protección de rama]
```

La validación reutilizable comprueba los archivos exigidos, `bluegreen.yml`, las rutas `x-bluegreen.ingress`, la exportación del contrato, la estructura de las referencias OpenBao y los Compose de aplicación e infraestructura si existen. El job independiente `repository-secrets` recibe de GitHub solo **booleanos de presencia**, nunca los valores secretos. El job final `blue-green` falla si cualquiera de los dos controles falla o se omite.

GitHub no entrega secretos del repositorio a las PR procedentes de forks. Por eso, un proyecto con despliegue remoto habilitado falla de forma cerrada en ese escenario. No se deben sustituir las credenciales reales por valores ficticios de producción.

**Una PR en verde valida el contrato y los manifiestos, pero no ejecuta los healthchecks reales de los contenedores.**

## 6. Release, publicación y despliegue opcional

Una vez fusionados los cambios, al publicar una **GitHub Release** se ejecuta el workflow generado `release.yml`. Primero ejecuta el mismo control local `blue-green`; si falla, no publica imágenes.

```mermaid
flowchart TD
    A[Publicar GitHub Release] --> B[Validación blue-green]
    B -->|Error| X[Detener publicación]
    B -->|Correcto| C[Construir imágenes OCI versionadas]
    C --> D[Publicar imágenes y registrar digests inmutables]
    D --> E{Despliegue remoto habilitado?}
    E -->|No| F[Imágenes publicadas; servidor sin cambios]
    E -->|Sí| G[Transferir paquete mediante SSH verificado]
    G --> H[Reconciliar Edge e infraestructura del proyecto]
    H --> I[Preparar slot Blue o Green inactivo]
    I --> J[Ejecutar hooks y healthchecks Docker]
    J --> K{Listo para conmutar?}
    K -->|No| L[Conservar la ruta anterior]
    K -->|Sí| M[Actualizar fragmento Caddy del proyecto]
    M --> N[Validar y recargar Caddy central]
    N --> O[Nuevo slot atiende tráfico]
```

El workflow construye los servicios que incluyen una definición `build` en Compose, publica las imágenes versionadas y registra sus referencias por digest. Si se habilita el destino remoto, transfiere el paquete y el manifiesto de digests mediante SSH y ejecuta `/usr/local/bin/bluegreen` únicamente si su revisión coincide con la del workflow.

En el servidor, la reconciliación de Edge es idempotente. Cada aplicación administra únicamente su fragmento `apps/<proyecto>.caddy`. El cambio de tráfico se realiza tras superar las operaciones del ciclo de vida y los healthchecks del slot inactivo. Si falla la publicación de rutas, el motor intenta restaurar la configuración anterior. Los servicios persistentes no se recrean al cambiar de slot.

**Requisitos en el servidor:** Docker/Compose, Edge compartido compatible, `.env` local sin secretos, acceso al registro OCI, healthchecks, volúmenes persistentes y, si corresponde, acceso limitado a OpenBao y entrega de secretos. Las comprobaciones de CI no instalan esa infraestructura ni migran un proxy existente.

## 7. Rollback y límites

Tras un despliegue correcto, el antiguo slot activo se conserva para restaurar sus rutas hasta que se reutiliza:

```bash
bluegreen rollback --dir . --project miapi --env-file .env
```

Este comando se ejecuta en el servidor autorizado, no en el validador de PR. El rollback conmuta las rutas de la aplicación: **no revierte migraciones de base de datos**, efectos en servicios externos, escrituras en volúmenes persistentes ni rotaciones de OpenBao. El esquema de la base de datos debe mantener compatibilidad temporal entre ambos slots.

**Retención de imágenes:** define `retention.images` en `deploy/bluegreen.yml` como entero no negativo (por defecto `0`; un null explícito es inválido). Cero conserva una generación completa para blue y una para green cuando existen ambos slots; un valor positivo conserva ese número de generaciones confirmadas adicionales, sin ampliar el rollback. Cada generación incluye todas las imágenes de aplicación e infraestructura persistente y puntual, incluidas las externas. Compose resuelve sus etiquetas a digests inmutables antes de adquirirlas y el motor las registra con la identidad de la release. Los reintentos de una release reutilizan los digests registrados. El motor registra las referencias exactas de releases desplazadas y las imágenes efectivamente adquiridas por despliegues abandonados, no las preexistentes que una release fallida se limita a declarar. Verifica las referencias conservadas y pendientes de todos los proyectos y contenedores Docker. La configuración nativa del servidor vincula explícitamente el directorio compartido al daemon local mediante el volumen durable de metadatos `bluegreen-host-scope`. Al actualizar una instalación existente, debe reconciliarse una vez la configuración del servidor; el despliegue no crea un ámbito ausente ni admite otro directorio o daemon. Solo elimina digests registrados y sin referencias, sin forzar. Los identificadores locales con etiquetas independientes quedan protegidos y sus candidatos permanecen registrados. Los errores de limpieza posteriores a la conmutación mantienen el tráfico confirmado y se reintentan con la misma release o `bluegreen recover`. No se elimina contenido del registro OCI. La resolución de digests externos sobrevive a una recuperación explícita mediante un único registro acotado y se reutiliza para la release y bundle exactos. El mantenimiento estable elimina los contenedores obsoletos de infraestructura cuya propiedad esté acreditada y que ya no declare ninguno de los slots retenidos, sin borrar volúmenes ni redes. El formato de evidencias actual está versionado y exige un conjunto completo; los estados históricos sin versión se leen únicamente con su identidad original. Las releases nuevas utilizan `APP_IMAGE`, nunca `APPLICATION_IMAGE` para el servicio `app`.

**Contratos de despliegue inmutables y aislamiento:** La validación exige que el proyecto Compose de aplicación se denomine `${PROJECT_NAME}-${DEPLOYMENT_SLOT}`, que cada servicio versionado use la variable de imagen inyectada desde su digest, que disponga de un healthcheck activo y que no publique puertos del host, fije nombres de contenedor, use la red del host ni comparta volúmenes externos o montajes de host escribibles. El inicializador no inventa healthchecks específicos de un framework; cada proyecto debe declararlos. El release tiene que proporcionar la imagen de todos los servicios de aplicación. El motor conserva una copia inmutable del directorio completo `deploy/`, identificada por su contenido, para las versiones activa y anterior, y consulta dicha copia durante los comandos Compose y el rollback. Modificar Compose requiere una versión nueva; la reconciliación de secretos se limita al contrato activo. Estas copias **no** versionan volúmenes, efectos externos ni archivos ajenos a `deploy/`. Una instalación previa con estado activo, pero sin una copia conservada, debe migrarse expresamente antes de desplegar una versión nueva.

`bluegreen config check` valida el contrato local y `bluegreen secrets plan` enumera los requisitos no sensibles. La autenticación SSH, los valores reales OpenBao, las redes, TLS y la migración de producción requieren comprobaciones específicas del entorno de destino.

### Recuperación de transacciones

Cada despliegue efectivo recrea los contenedores de aplicación del slot inactivo, aunque no cambie la imagen, para montar el snapshot correcto de secretos. Un despliegue idéntico no recrea contenedores. El motor registra una transacción durable en el archivo existente `.bluegreen/state.json` antes de modificar el slot inactivo. El registro incluye el bundle inmutable de destino, manifiesto del release, hash del lifecycle e identidad del snapshot de secretos. Tanto el despliegue como el rollback registran la fase de conmutación antes de modificar Caddy; las identidades estables de los slots se confirman únicamente tras la recarga aceptada por Caddy. Que el archivo de rutas coincida no acredita que el proceso Caddy haya aplicado esa configuración.

Con dos slots, un tercer despliegue (incluida una rotación de credenciales) debe reutilizar el anterior. Se invalida su registro de rollback **antes** de modificarlo. Una preparación fallida no debe anunciar como recuperable una versión sobrescrita. Tras una conmutación correcta, el antiguo slot activo pasa a ser el anterior. El despliegue, rollback y migración comprueban los identificadores OCI inmutables locales, etiquetas de proyecto y servicio Compose, ejecución y salud reales de los contenedores de aplicación. Los despliegues nuevos comprueban además toda la infraestructura persistente: el proyecto Compose efectivo debe ser `${PROJECT_NAME}-infrastructure`, la imagen debe corresponder al digest autorizado y los contenedores deben estar en ejecución y saludables si declaran healthcheck. Sin sonda se admite la ausencia de estado de salud, no un estado de error. Se verifica antes de las operaciones dependientes y de la conmutación. Los hooks deben resolver la imagen inmutable autorizada, terminar correctamente y conservar su identidad local. El rollback y la reconciliación automática de secretos no verifican la infraestructura compartida contra una imagen histórica.

Si un comando se interrumpió o se desconoce su resultado, se ejecuta en el servidor:

```bash
bluegreen recover --dir . --project miapi --env-file .env
```

La recuperación restablece de forma determinista el último tráfico confirmado utilizando el bundle y snapshot retenidos, confirma la recarga real de Caddy y elimina únicamente el proyecto de aplicación inactivo abandonado por un despliegue interrumpido. No elimina volúmenes, revierte imágenes de infraestructura compartida ni efectos externos, vuelve a ejecutar hooks, solicita nuevos secretos ni cambia rutas de otros proyectos. El mantenimiento estable posterior elimina únicamente los contenedores obsoletos verificados que ya no declara ninguno de los slots retenidos. Un rollback interrumpido conserva las dos versiones registradas. Solo después de recuperar correctamente se borra el registro pendiente y se purgan artefactos obsoletos. Si no había un primer release confirmado, se retiran sus rutas no confirmadas. Ante fallos de recuperación se mantiene el registro; si la versión retenida no puede recibir tráfico de forma segura, faltan artefactos o existe un conflicto de rutas con otro proyecto, se rechaza la recuperación. Repetir `recover` tras confirmar una transacción no la revierte; repetir `rollback` sí solicita un nuevo rollback.

El despliegue y rollback recuperan una transacción incompleta antes de iniciar otra operación. El mismo bloqueo protege la recuperación, migración y reconciliación automática. Un estado estable anterior sigue siendo legible; un estado interrumpido escrito por un motor antiguo carece del registro completo y se rechaza. Antes de actualizar el motor deben terminarse o resolverse expresamente las operaciones pendientes antiguas y comprobarse los slots y rutas reales. El modelo de dos slots no garantiza tres versiones simultáneamente recuperables; Docker, Caddy y el estado no constituyen una transacción ACID distribuida.

### Migración de una instalación heredada

La migración se ejecuta en el servidor de despliegue antes de habilitar el nuevo motor en los workflows. No deben concurrir operaciones administrativas. Se conserva el estado del despliegue, el entorno local y los snapshots de secretos existentes. Se necesitan archivos históricos autenticados de forma independiente que contengan el directorio `deploy/` exacto de la versión activa y, si está registrada, de la anterior. Se mantienen sus permisos y rutas relativas y se sitúan fuera del directorio de despliegue.

El comando siguiente calcula la identidad del bundle desde el **archivo histórico autenticado**, nunca desde el directorio mutable de entrada:

```bash
bluegreen migrate digest --dir /archivo/fiable/v1
```

La versión y el SHA-256 se contrastan con el archivo autenticado o el inventario de releases antes de trasladarlo al servidor. Calcular un digest de una copia no verificada no demuestra su procedencia histórica. El motor no puede reconstruir los archivos perdidos ni acreditar por sí solo que un archivo corresponda a un despliegue pasado.

```bash
bluegreen migrate --dir /srv/miapi --project miapi --env-file .env \
  --active-dir /archivo/fiable/v2 --active-version v2 --active-sha256 "$ACTIVE_SHA256" \
  --previous-dir /archivo/fiable/v1 --previous-version v1 --previous-sha256 "$PREVIOUS_SHA256"
```

Los tres argumentos de la versión anterior son obligatorios cuando el estado registra una versión anterior; únicamente se omiten si nunca existió. La migración bloquea el estado existente, comprueba la identidad de las versiones históricas, lifecycle, rutas, inventario de imágenes y archivos de snapshots de secretos, verifica el contenido del archivo y contrasta los contenedores en ejecución de cada slot con los identificadores OCI inmutables locales y su salud. Publica los bundles antes de sustituir el estado mediante una única escritura durable. No descarga imágenes, recrea contenedores, rota secretos, ejecuta hooks ni cambia las rutas de Edge. Repetir la operación con las mismas evidencias es seguro mientras las versiones registradas no cambien.

Si no se acredita un contrato histórico, falta un slot registrado o no está saludable, el contrato antiguo incumple las restricciones actuales de aislamiento o falta un snapshot de secretos, la migración se rechaza. Deben recuperarse los requisitos verificables antes de repetirla; no existe adopción implícita del directorio mutable `deploy/` ni se inventa historial de rollback. Si se interrumpe el servidor tras publicar los bundles pero antes de persistir el estado, los bundles verificados pueden reutilizarse al repetir la operación. El procedimiento no restaura volúmenes externos, archivos locales del servidor ni valores de secretos.

## Referencias

- [README principal](../README.md)
- [Ciclo de secretos (GitHub y OpenBao opcional)](secrets.es.md)
- [Arquitectura de Edge compartido](edge.md)
- [Proyecto de pruebas end-to-end](../tests/fixtures/remote-e2e/README.md)
- [Workflow reutilizable de validación](../.github/workflows/validate-consumer.yml)
- [Tests de generación y CLI](../.github/workflows/test-cli.yml)
- [Documentación en inglés](README.md)
