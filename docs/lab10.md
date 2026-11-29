# ЛР10. SQLite, транзакции и долговременный аудит

Драйвер github.com/mattn/go-sqlite3 зафиксирован на v1.14.49. Сборке нужны
CGO_ENABLED=1 и gcc. После получения зависимости штатная проверка работает
офлайн.

~~~bash
mkdir -p -m 700 ./var
mkdir -p -m 700 ./var/artifacts
CGO_ENABLED=1 go run ./cmd/au-guard serve --addr 127.0.0.1:8080 \
  --artifact-root ./var/artifacts --db ./var/state.db \
  --tokens-file "$HOME/.config/au_guard/tokens.json"
~~~

Каталог ./var должен иметь режим 0700, файл базы имеет режим 0600.
Сервер открывает БД и применяет встроенные миграции 001 и 002 до открытия
HTTP-порта. Повторные открытия используют schema_migrations. Readiness
проверяет доступность соединения с deadline.

## Контракты

- Приём события фиксирует events, decisions и успешный audit одной
  транзакцией. Повтор event_id даёт 409 duplicate_event. Решение можно
  прочитать через Store.ListDecisions.
- Подтверждение связывает исходного оператора, отдельного
  администратора, инструмент, цель, digest и срок. Отмена ЛР09
  сохраняется в базе. SQL-статус cancelled отдаётся как canceled в HTTP.
- Перед mark_reviewed зарегистрируйте целевое событие через POST /v1/events.
  ReviewLog теперь представлен строками review_actions с внешними ключами.
- Для безопасного повтора mark_reviewed передайте заголовок Idempotency-Key.
  Совпавшие actor, key, tool и digest после перезапуска дают точные байты
  сохранённого ответа с Idempotency-Replayed: true. При том же ключе и
  другом tool или digest возвращается 409 idempotency_conflict.
  Без заголовка повтор использованного approval по-прежнему возвращает 409.
- Начало write-транзакции использует BEGIN IMMEDIATE. Если другой процесс
  уже начал запись, SQLite ждёт освобождения блокировки ограниченное время.
  Переход approval, действие, успешный audit и ответ идемпотентности
  фиксируются вместе. Apply работает только с переданной SQL-транзакцией.

## Аудит и политика хранения

Приложение добавляет строки аудита через INSERT. При наличии прав на файл
БД его владелец может изменить журнал. Политика хранения событий составляет
90 дней, аудит сохраняется. Физическое удаление выключено: внешние ключи
решений и review_actions сохраняют доказательства, а удаление активных
заявок запрещено. При ошибках HTTP возвращает категорию без SQL-текста,
полей события и credentials.

~~~bash
GOPROXY=off go test -count=1 -v ./internal/store
GOPROXY=off go test -count=1 -v -run '^TestLab10HTTPRestart$' ./internal/httpapi
./scripts/check.sh
~~~

## Дополнительное задание. Dry-run миграций

~~~bash
GOPROXY=off go run ./cmd/au-guard migrate --dry-run --db ./var/state.db
GOPROXY=off go test -v -count=1 -run '^TestMigrationDryRun$' ./internal/store
~~~

Команда показывает известные версии и число DDL-операторов, которые
предстоит выполнить. Для новой базы в число DDL включено создание
schema_migrations. Записи версий в эту таблицу в число DDL не входят.
Для существующей базы используется read-only соединение. Для
отсутствующей базы план строится по встроенным SQL-файлам без открытия
SQLite. Тест сравнивает файл с состоянием до dry-run побайтово.
