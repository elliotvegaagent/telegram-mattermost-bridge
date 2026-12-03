# Telegram ↔ Mattermost Bridge на Go

**Русский** | [English](README.en.md)

Самостоятельная Go-реализация двустороннего моста между одной или несколькими
парами «Telegram-группа ↔ приватный Mattermost-канал». Проект совместим со схемой
SQLite Python-версии и может продолжить работу с её offset, checkpoint, связями
тредов и состоянием реакций.

```text
Telegram long polling ─┐
                      ├→ Gateway.Accept(event) → SQLite inbox/outbox → delivery worker
Mattermost WebSocket ──┘                         ↕ message/thread/reaction links
```

`Gateway` — глубокий модуль с одним входным интерфейсом `Accept`. Адаптеры только
нормализуют внешние события и выполняют доставку; дедупликация, retry, durable
outbox, треды, edit и реакции находятся внутри Gateway.

## Возможности

- самостоятельное сообщение создаёт новый диалог, Reply сохраняет тред;
- формат авторов: в обеих системах префикс `Антон: ` выводится курсивом,
  а основной текст продолжается обычным шрифтом в той же строке;
- текст, фото, document, video, audio, voice, animation и Telegram-альбомы;
- если Telegram отклоняет фото с `PHOTO_INVALID_DIMENSIONS`, мост отправляет исходное изображение как файл, сохраняя привязку к диалогу и не повторяя уже доставленный текст;
- Telegram `rich_message`: текст, заголовки, вложенные списки, код, цитаты и таблицы
  передаются безопасным текстом с сохранением структуры, включая правки и Reply;
- несколько Mattermost-файлов отправляются последовательно, не более пяти на пост;
- безопасное экранирование Mattermost Markdown и всех внешних `@mention`;
- бесшумное редактирование уже связанного текстового сообщения;
- удаление Mattermost-поста удаляет все связанные сообщения bridge-бота в
  Telegram без отдельной нотификации (в пределах 48-часового лимита Telegram);
- реакции `👍`, `👎`, `❤️`, `🔥`, `🎉`, `✅`, `👀`, `😂` в обе стороны;
- имя и аватар Telegram-автора через Mattermost override, если разрешено сервером;
- несколько независимых пар через `BRIDGE_PAIRS`;
- SQLite WAL, durable inbox/outbox, дедупликация и dead letter;
- retry для сетевых ошибок, `429` и `5xx`, с `Retry-After` и backoff до 5 минут;
- REST-восстановление Mattermost после WebSocket-разрыва с перекрытием 5 минут;
- JSON-логи без токенов и текста сообщений;
- `/healthz` и `/readyz`, degraded при недоступном адаптере или очереди старше 10 минут.

Telegram разрешает боту поставить только одну реакцию на сообщение, поэтому там
показывается последняя активная реакция. В Mattermost одновременно сохраняются
все поддерживаемые реакции; технически они принадлежат bridge-боту.

Вложенные медиа в `rich_message` пока не поддерживаются. Такие сообщения и
неизвестные форматы получают статус `unsupported` в `inbox_events` без доставки
частичного содержимого. Сохраняются только ID, `route_id`, `content_type` и
`diagnostic_reason`; тело удаляется. В лог пишется `unsupported_event` без текста.
Это отдельный диагностический статус, не успешная доставка и не задача retry.
Telegram offset продвигается после записи диагностики, чтобы одно неизвестное
сообщение не блокировало следующие. Для проверки используйте read-only SQL:

```sql
SELECT event_id, source_message_id, route_id, content_type, diagnostic_reason
FROM inbox_events WHERE status = 'unsupported' ORDER BY received_at_ms DESC;
```

## Конфигурация

```bash
cp .env.example .env
chmod 600 .env
```

Обязательные переменные:

| Переменная | Назначение |
|---|---|
| `MM_URL` | HTTPS URL Mattermost |
| `MM_BOT_TOKEN` | token отдельного Mattermost bot account |
| `MM_CHANNEL_ID` | канал Mattermost для одной пары |
| `TG_BOT_TOKEN` | token Telegram-бота |
| `TG_CHAT_ID` | Telegram group/supergroup ID для одной пары |
| `DB_PATH` | SQLite, в Compose `/data/bridge.db` |

Для нескольких пар `BRIDGE_PAIRS` заменяет `MM_CHANNEL_ID` и `TG_CHAT_ID`:

```env
BRIDGE_PAIRS=[{"id":"default","tg_chat_id":-1001111111111,"mm_channel_id":"channel_a"},{"id":"customer-b","tg_chat_id":-1002222222222,"mm_channel_id":"channel_b"}]
```

Для существующей пары сохраняйте ID `default`, чтобы использовать её checkpoint.
По умолчанию имя автора Mattermost передаётся в Telegram. Для обезличенного
направления Mattermost → Telegram укажите для нужной пары
`"mm_to_tg_author_mode":"hidden"`; обратное направление останется без изменений:

```env
BRIDGE_PAIRS=[{"id":"default","tg_chat_id":-1001111111111,"mm_channel_id":"channel_a"},{"id":"customer-b","tg_chat_id":-1002222222222,"mm_channel_id":"channel_b","mm_to_tg_author_mode":"hidden"}]
```

Через `@BotFather` отключите Privacy Mode и заново добавьте бота в группу либо
сделайте его администратором. Для событий реакций бот должен быть администратором.
Mattermost bot account должен состоять только в нужной команде и каналах.

## Запуск

Проверка токенов, ID, членства и записи SQLite:

```bash
docker compose build
docker compose run --rm bridge doctor
```

Первый запуск новой базы намеренно удаляет накопленные Telegram updates и ставит
Mattermost checkpoint «сейчас»:

```bash
docker compose run --rm bridge init
docker compose up -d
```

Повторный `init` запрещён; осознанный сброс checkpoint выполняется `init --force`.

```bash
curl --fail http://127.0.0.1:8080/healthz
curl --fail http://127.0.0.1:8080/readyz
docker compose logs -f bridge
```

После запуска можно отправить по одному явно помеченному тестовому сообщению в
каждую сторону через durable pipeline:

```bash
docker compose run --rm bridge smoke --confirm
```

Без Docker:

```bash
go run ./cmd/bridge doctor
go run ./cmd/bridge init
go run ./cmd/bridge run
```

## Переход с Python-версии

Go и Python используют одинаковые миграции 1–2. Два процесса нельзя запускать
одновременно с одним Telegram token или одним SQLite-файлом.

1. Убедитесь, что `/readyz` Python-версии показывает пустую активную очередь.
2. Остановите Python-контейнер и сделайте резервную копию `bridge.db` вместе с WAL/SHM.
3. Скопируйте `.env` без вывода секретов.
4. Для использования прежнего Docker volume запускайте production override:

   ```bash
   docker compose -f compose.yaml -f compose.production.yaml build
   docker compose -f compose.yaml -f compose.production.yaml run --rm bridge doctor
   docker compose -f compose.yaml -f compose.production.yaml up -d
   ```

`init` при миграции выполнять не нужно. Для отката остановите Go Compose и снова
запустите прежний Python Compose: схема базы и связи остаются совместимыми.

## Разработка и проверка

```bash
go test ./...
go test -race ./...
go vet ./...
go build ./cmd/bridge
```

Тесты используют временные SQLite и локальные fake HTTP/WebSocket endpoints; реальные
секреты не требуются.

## Гарантии доставки

Событие и checkpoint фиксируются атомарно до продвижения Telegram offset или
Mattermost checkpoint. После успешной доставки payload удаляется из SQLite, а ID,
статус и связи остаются. Семантика at-least-once: авария строго между внешней
отправкой и записью результата теоретически может создать один дубль.

Редактирование файла, custom/paid emoji, интерактивные опросы, синхронное удаление
чужих Telegram-сообщений и восстановление реакций Mattermost из истории не входят
в текущую версию.

## Лицензия

Проект распространяется по лицензии [MIT](LICENSE).

## Rocket.Chat ↔ Mattermost

Модуль Rocket.Chat использует то же ядро, очередь и SQLite, что и Telegram.
Первую связку можно запустить отдельным контейнером с отдельной базой, не меняя
работающий Telegram-мост. Каждый Mattermost-канал принадлежит одному маршруту.

1. Скопируйте `.env.rocketchat.example` в `.env.rocketchat`, заполните адреса,
   токены и IDs. Учётные записи должны состоять в каналах. Rocket.Chat-аккаунт
   может использоваться и вручную: мост подавляет только собственные копии,
   определяя их по сохранённым идентификаторам, а не только по автору.
2. Выполните команды ниже. Для нового контейнера Telegram-токен не нужен.
3. После запуска проверьте `http://127.0.0.1:8081/readyz`.

```sh
docker compose -p rocketchat-bridge -f compose.rocketchat.yaml build
docker compose -p rocketchat-bridge -f compose.rocketchat.yaml run --rm bridge doctor
docker compose -p rocketchat-bridge -f compose.rocketchat.yaml run --rm bridge init
docker compose -p rocketchat-bridge -f compose.rocketchat.yaml run --rm bridge smoke --confirm --route rocketchat-test
docker compose -p rocketchat-bridge -f compose.rocketchat.yaml up -d
```

Smoke запускайте при остановленном worker этой базы; он отправляет сообщения
в обоих направлениях и автоматически удаляет свои копии. `doctor`, `init` и
`smoke` принимают `--route ID`. Rocket.Chat-only init не меняет Telegram offset.
История до init не импортируется. Остановка нового Compose-проекта — откат,
не затрагивающий Telegram. Не используйте одну SQLite-базу для двух процессов.

Поддерживаются текст, фото/файлы, подписи, треды, тихие правки текста,
удаление связанных копий и реакции 👍 👎 ❤️ 🔥 🎉 ✅ 👀 😂 🆗 👌. Имена в обе стороны
передаются курсивным префиксом. Реакции агрегируются от бота, без переноса
количества участников. Удаление копии не удаляет оригинал; корень с ответами
сохраняется как `[Сообщение удалено]`. При сокращении длинной правки ненужные
текстовые части становятся `[Продолжение удалено]`, сохраняя ответы на них.
Замена вложений при правке, E2EE, опросы и сопоставление аккаунтов не поддерживаются.

Rocket.Chat: WebSocket DDP + REST `chat.syncMessages` с периодической сверкой,
перекрытием пять минут и долговечными checkpoint. Удаления требуют разрешения
на удаление собственных сообщений и допуска настроек сервера; обход временных
ограничений не запрашивается автоматически. Проверено для API 8.9.
Доставка at-least-once: текст использует стабильный `_id`, при повторе загрузки
файла мост ищет уже подтверждённую копию в треде. Ошибка между отправкой
в Mattermost и сохранением результата всё ещё может дать единичный дубль.
Секреты и реальные маршруты хранятся только в закрытом env-файле.

Разметка Mattermost преобразуется в диалект Rocket.Chat: жирный и курсивный текст,
зачёркивание, цитаты, списки, ссылки, строчный и блочный код. Файлы, отправленные
через «Ответить», остаются в связанном треде. Допустимые MIME-типы и размеры
вложений определяются настройками сервера Rocket.Chat.

При совместном использовании аккаунта вручную и мостом одинаковую реакцию
одного аккаунта нельзя различить по инициатору; для полной независимости
реакций используйте отдельную учётную запись для общения.
