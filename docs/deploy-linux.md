# Mercury на Linux-сервере

Mercury — один бинарник. Есть два способа поставить его на сервер (готовые сборки — в разделе «Установка из релиза» ниже):

1. **Docker Compose**: Mercury и PostgreSQL одним файлом. Проще всего.
2. **Один бинарник под systemd**: SQLite по умолчанию, PostgreSQL по желанию.

В обоих случаях Mercury слушает только локальный адрес, а наружу его выставляет обратный прокси с HTTPS (раздел ниже).

## Установка из релиза

Готовые сборки лежат на странице [Releases](https://github.com/LLC-Mercury/mercury/releases): бинарники для Linux (amd64 и arm64) и образ Docker. Версия называется `vX.Y.Z`; теги с дефисом (`v0.2.0-rc1`) — предварительные.

Бинарники. Выберите архив под архитектуру сервера (`uname -m`: `x86_64` — это amd64, `aarch64` — arm64):

```sh
V=v0.1.0   # нужная версия
curl -fLO https://github.com/LLC-Mercury/mercury/releases/download/$V/mercury_${V}_linux_amd64.tar.gz
curl -fLO https://github.com/LLC-Mercury/mercury/releases/download/$V/SHA256SUMS
sha256sum -c SHA256SUMS --ignore-missing
# по желанию: проверка подписи сборки (нужен gh)
gh attestation verify mercury_${V}_linux_amd64.tar.gz --repo LLC-Mercury/mercury
tar -xzf mercury_${V}_linux_amd64.tar.gz && cd mercury_${V}_linux_amd64
sudo install -m 0755 mercury mercuryctl /usr/local/bin/
mercury version
```

В архиве рядом лежат `deploy/mercury.service`, `deploy/mercury.env.example` и эта инструкция. Дальше идите по шагам [способа 2](#способ-2-один-бинарник-под-systemd), начиная с создания пользователя: собирать бинарник самому не нужно.

Образ Docker. Готовый образ — `ghcr.io/llc-mercury/mercury:<версия>` (или `:latest`, он указывает на последний стабильный релиз), для amd64 и arm64. Чтобы взять его вместо локальной сборки, в Compose задайте `MERCURY_IMAGE`:

```sh
export MERCURY_IMAGE=ghcr.io/llc-mercury/mercury:v0.1.0
docker compose -f deploy/docker-compose.yml --env-file deploy/.env pull mercury
docker compose -f deploy/docker-compose.yml --env-file deploy/.env up -d --no-build
```

Без `MERCURY_IMAGE` Compose собирает образ `mercury:local` из исходников, как в способе 1. Версию запущенного сервера показывает `mercury version` (в образе: `docker compose ... exec mercury /mercury version`) и поле `version` в `GET /api/v1/meta`.

## Что нужно знать заранее

- `MERCURY_PUBLIC_URL` — адрес, по которому люди открывают Mercury, например `https://mercury.example.com`. От него зависят ссылки в письмах и флаг `Secure` у кук. С `https://` куки получают `Secure`.
- `MERCURY_MASTER_KEY` — 32 случайных байта в base64: `openssl rand -base64 32`. Ключ шифрует сохранённые секреты. Потеряете ключ — секреты не прочитать. Если ключ не задан, Mercury создаст файл `master.key` в папке данных при первом запуске. Тогда этот файл надо сохранять в резервных копиях.
- `MERCURY_OPERATOR_EMAILS` — адреса операторов сервера (страница «Оператор», тарифы, встроенный Python). Зарегистрируйте этот адрес сразу, пока регистрация открыта.
- `MERCURY_ALLOW_SIGNUP=false` закрывает регистрацию, когда нужные люди уже зарегистрированы.

Полный список настроек — в таблице в [README](../README.md).

## Способ 1. Docker Compose

Нужны Docker с плагином Compose (версия 2.17 или новее) и около 1 ГБ свободной памяти.

```sh
git clone <адрес репозитория> mercury && cd mercury
cp deploy/.env.example deploy/.env
# заполните deploy/.env: MERCURY_PUBLIC_URL, MERCURY_MASTER_KEY, POSTGRES_PASSWORD
docker compose -f deploy/docker-compose.yml --env-file deploy/.env up -d --build
```

Что делает файл:

- собирает образ из `deploy/Dockerfile` (консоль и бинарник внутри; финальный образ distroless, без shell);
- поднимает PostgreSQL 17 с pgvector, `shm_size: 1gb` и `max_connections=200`;
- публикует Mercury на `127.0.0.1:8080`;
- держит `init: true`: встроенному Python нужен процесс, который подбирает «осиротевшие» процессы;
- проверяет здоровье командой `mercury healthcheck` (GET `/healthz` на `MERCURY_ADDR`). В образе нет curl, поэтому проверку делает сам бинарник.

Проверка:

```sh
docker compose -f deploy/docker-compose.yml --env-file deploy/.env ps      # mercury должен быть healthy
curl -fsS http://127.0.0.1:8080/readyz
```

Скрипт `deploy/smoke.sh` делает то же, что CI: регистрирует аккаунт, входит, создаёт орбиту, перезапускает контейнер. Запускайте его только на пустом тестовом стенде: он создаёт аккаунт `smoke-…@example.com`.

Данные лежат в двух томах: `mercury-data` (папка данных Mercury: файлы, Python, плагины) и `postgres-data` (база).

Без PostgreSQL, на SQLite: запустите только сервис `mercury`, уберите `MERCURY_DB` и `depends_on`. Папка данных `/data` — том `mercury-data`.

Mercury в контейнере работает не от root, а от пользователя с UID 65532. Именованный том `mercury-data` получает нужного владельца сам. Если вместо тома подключаете папку с сервера, отдайте её этому пользователю: `sudo chown -R 65532:65532 /путь/к/папке`.

## Способ 2. Один бинарник под systemd

1. Скачайте бинарник из релиза (раздел выше) или соберите его (`CGO_ENABLED=0 go build -trimpath -ldflags "-s -w" -o mercury ./cmd/mercury`) и положите его в `/usr/local/bin/mercury`.
2. Создайте пользователя и настройки:

```sh
sudo useradd --system --home-dir /var/lib/mercury --shell /usr/sbin/nologin mercury
sudo install -m 0755 mercury /usr/local/bin/mercury
sudo install -d -m 0750 -o root -g mercury /etc/mercury
sudo install -m 0640 -o root -g mercury deploy/mercury.env.example /etc/mercury/mercury.env
sudoedit /etc/mercury/mercury.env
```

3. Поставьте unit и запустите:

```sh
sudo install -m 0644 deploy/mercury.service /etc/systemd/system/mercury.service
sudo systemctl daemon-reload
sudo systemctl enable --now mercury
systemctl status mercury
```

Папку `/var/lib/mercury` systemd создаёт сам (`StateDirectory=mercury`) и отдаёт пользователю `mercury`. В ней база SQLite, `master.key`, файлы, Python и плагины.

Что включает защита в unit (`deploy/mercury.service`):

- `NoNewPrivileges`, `ProtectSystem=strict`, `ProtectHome`, `PrivateTmp`, `PrivateDevices`, запрет изменения ядра и cgroup;
- запись только в `/var/lib/mercury`;
- сокеты только `AF_UNIX`, `AF_INET`, `AF_INET6`;
- нет привилегий (`CapabilityBoundingSet=` пустой).

Чего в unit **нет** намеренно:

- `MemoryDenyWriteExecute`: плагины работают на wazero, а он компилирует код в память;
- `NoExecPaths` и `SystemCallFilter`: встроенный Python ставится в папку данных и запускает там процессы. Добавляйте эти параметры, только если проверили Python и плагины с ними.

Если нужны MCP-серверы как локальные процессы (`MERCURY_MCP_STDIO`), помните: `ProtectHome` и `ProtectSystem=strict` ограничивают и их. Программам, которым нужна своя папка, дайте путь в `ReadWritePaths`.

Порт ниже 1024 без прокси: раскомментируйте `CAP_NET_BIND_SERVICE` в unit. Лучше оставить порт 8080 на `127.0.0.1` и поставить прокси.

## Обратный прокси с HTTPS

Mercury слушает `127.0.0.1:8080` (в Docker Compose это уже так; для systemd задайте `MERCURY_ADDR=127.0.0.1:8080`). Прокси принимает 443 и ходит к нему.

Что значат настройки:

- `MERCURY_PUBLIC_URL` (флаг `-public-url`) — внешний адрес с `https://`. Без него ссылки в письмах и Stripe, а также куки будут неверными.
- `MERCURY_TRUST_PROXY=true` (флаг `-trust-proxy`) — Mercury берёт адрес клиента из **последнего** значения `X-Forwarded-For`. Это нужно для ограничений по адресу и журналов. Включайте, только если Mercury слушает локальный адрес и до него доходит лишь ваш прокси. Иначе любой подставит чужой адрес.
- Прокси должен передавать заголовок `Host` без изменений. Mercury сравнивает `Origin` запроса с `Host` и с адресом из `MERCURY_PUBLIC_URL`. Если подменить `Host` (например, на `127.0.0.1:8080`), запросы на изменение получат `403 bad_origin`.
- Ответы-потоки (SSE: события консоли, ответы модели по токенам) нельзя буферизовать и нельзя рвать по короткому таймауту.

### Caddy

Caddy сам получает сертификат и не буферизует потоки.

```caddyfile
mercury.example.com {
	encode zstd gzip
	reverse_proxy 127.0.0.1:8080 {
		flush_interval -1
	}
}
```

`Host` и `X-Forwarded-For` Caddy передаёт сам. `flush_interval -1` отправляет каждый кусок ответа сразу.

### nginx

Сертификат получите любым способом (например, `certbot --nginx`).

```nginx
server {
    listen 443 ssl http2;
    server_name mercury.example.com;

    ssl_certificate     /etc/letsencrypt/live/mercury.example.com/fullchain.pem;
    ssl_certificate_key /etc/letsencrypt/live/mercury.example.com/privkey.pem;

    # Загрузка документов: не меньше MERCURY_MAX_UPLOAD_MB (по умолчанию 15) плюс запас.
    client_max_body_size 64m;

    location / {
        proxy_pass http://127.0.0.1:8080;
        proxy_http_version 1.1;
        proxy_set_header Host $host;
        proxy_set_header X-Real-IP $remote_addr;
        proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
        proxy_set_header X-Forwarded-Proto $scheme;
        proxy_set_header Connection "";

        # SSE и потоки ответов модели: без буфера, с долгим ожиданием.
        proxy_buffering off;
        proxy_cache off;
        proxy_read_timeout 3600s;
        proxy_send_timeout 3600s;
    }
}

server {
    listen 80;
    server_name mercury.example.com;
    return 301 https://$host$request_uri;
}
```

Mercury сам отправляет заголовок `X-Accel-Buffering: no` для потока событий, но `proxy_buffering off` надёжнее: он действует на все потоки.

## Резервные копии

Копируйте **папку данных** и **базу**. Мастер-ключ лежит либо в `MERCURY_MASTER_KEY` (сохраните значение отдельно, в менеджере секретов), либо в `master.key` внутри папки данных.

### SQLite (по умолчанию)

База — файл `mercury.db` в папке данных (рядом `mercury.db-wal` и `mercury.db-shm`). Два способа:

```sh
# 1. Без остановки (нужен пакет sqlite3):
sudo -u mercury sqlite3 /var/lib/mercury/mercury.db ".backup '/var/backups/mercury/mercury-$(date +%F).db'"

# 2. С остановкой: копируйте файл вместе с -wal и -shm.
sudo systemctl stop mercury
sudo cp -a /var/lib/mercury/mercury.db* /var/backups/mercury/
sudo systemctl start mercury
```

Не копируйте один `mercury.db` у работающего сервера: свежие записи могут лежать в `-wal`.

### PostgreSQL

```sh
# Docker Compose:
docker compose -f deploy/docker-compose.yml --env-file deploy/.env exec -T postgres \
  pg_dump -U mercury -Fc mercury > mercury-$(date +%F).dump

# Свой сервер PostgreSQL:
pg_dump -Fc "postgres://mercury:ПАРОЛЬ@127.0.0.1:5432/mercury" > mercury-$(date +%F).dump
```

Восстановление в пустую базу: `pg_restore --no-owner -d mercury mercury-2026-01-01.dump`.

### Папка данных

В ней файлы баз знаний, установленный Python, плагины и `master.key`.

```sh
# systemd:
sudo tar -C /var/lib -czf mercury-data-$(date +%F).tar.gz mercury
# Docker: том mercury-data
docker run --rm -v mercury_mercury-data:/data -v "$PWD":/backup alpine tar -C /data -czf /backup/mercury-data.tar.gz .
```

Имя тома в Docker начинается с имени проекта Compose (`docker volume ls`). Если файлы лежат в S3 (`MERCURY_STORAGE=s3`), копируйте корзину средствами S3.

Проверяйте восстановление: раз в квартал поднимите копию на отдельном стенде.

## Обновление

Docker Compose:

```sh
git pull
docker compose -f deploy/docker-compose.yml --env-file deploy/.env up -d --build
```

С готовым образом: поменяйте версию в `MERCURY_IMAGE`, выполните `pull mercury` и `up -d --no-build`, как в разделе «Установка из релиза».

Миграции базы Mercury выполняет при старте сам. Перед обновлением сделайте копию базы. Откат на старую версию после миграции не поддерживается: возвращайтесь через копию.

systemd:

```sh
sudo install -m 0755 mercury-new /usr/local/bin/mercury
sudo systemctl restart mercury
journalctl -u mercury -n 50 --no-pager
```

Версию показывает `mercury version`, она же — поле `version` в `GET /api/v1/meta`.

## Остановка

Mercury ловит `SIGTERM`: перестаёт принимать запросы, даёт текущим закончиться (3 секунды), обрывает открытые потоки, останавливает фоновые задачи и процессы Python и закрывает базу. Всё это занимает не больше 8 секунд, меньше, чем 10-секундная пауза Docker перед `SIGKILL`. Для systemd в unit стоит `TimeoutStopSec=30`.

## Журналы

Mercury пишет журнал в stdout, одна JSON-строка на событие (`MERCURY_LOG_FORMAT=text` для людей, `MERCURY_LOG_LEVEL=debug` для отладки).

```sh
journalctl -u mercury -f                      # systemd
journalctl -u mercury --since "1 hour ago" -p warning
docker compose -f deploy/docker-compose.yml --env-file deploy/.env logs -f mercury   # Docker Compose
```

Метрики Prometheus — `GET /metrics`. Задайте `MERCURY_METRICS_TOKEN`, если прокси выставляет этот путь наружу; лучше закройте `/metrics` на прокси.

Готовность: `GET /readyz` (база, хранилище файлов, события). Живость: `GET /healthz`.

## Сколько ресурсов нужно

Замеры в CI (`bench/measure.sh`, бинарник без нагрузки):

| Что | Значение |
|---|---|
| Холодный старт до готовности | около 121 мс |
| Память в простое (RSS) | около 33 МБ |
| Размер бинарника | 32 МБ |

Это бюджет самого Mercury. Под нагрузкой память растёт с числом одновременных ответов модели и запусков процессов. Встроенный Python добавляет до 512 МБ на запуск (`MERCURY_PYTHON_MEMORY_MB`). PostgreSQL с `shared_buffers=512MB` занимает ещё память под кэш. Для небольшой команды хватает 2 ядер и 2 ГБ.

Ограничить память процесса можно через systemd (`MemoryHigh`, `MemoryMax` в unit) или `mem_limit` в Compose. Mercury учитывает лимит cgroup и сам подстраивает сборщик мусора.

## Если не получилось

| Симптом | Причина |
|---|---|
| `403 bad_origin` при входе | прокси подменяет `Host`, или `MERCURY_PUBLIC_URL` не совпадает с адресом в браузере |
| после входа сразу выкидывает | `MERCURY_PUBLIC_URL` с `https://`, а открыли по `http://` (куки `Secure` не сохраняются) |
| консоль не обновляется сама, ответы приходят целиком в конце | прокси буферизует потоки (nginx: `proxy_buffering off`) |
| `mkdir /data/...: permission denied` | папка данных подключена с сервера и принадлежит root: `sudo chown -R 65532:65532 <папка>` |
| контейнер `unhealthy` | `docker compose logs mercury`; чаще всего неверный `MERCURY_MASTER_KEY` или пароль базы |
| `could not resize shared memory segment` | у PostgreSQL мало `/dev/shm`: нужен `shm_size: 1gb` |
| процесс Python не стартует под systemd | что-то из защиты закрывает папку данных: проверьте `ReadWritePaths` и права на `/var/lib/mercury` |
