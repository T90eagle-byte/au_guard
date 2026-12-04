# ЛР14. Провайдер-независимая интеграция с моделью

## Локальный запуск

Из корня репозитория запустите модель на записанных ответах.

```bash
env -u AU_GUARD_API_KEY GOPROXY=off GOFLAGS=-mod=vendor \
    go run ./cmd/au-guard model --case plain
env -u AU_GUARD_API_KEY GOPROXY=off GOFLAGS=-mod=vendor \
    go run ./cmd/au-guard model --case lookup
env -u AU_GUARD_API_KEY GOPROXY=off GOFLAGS=-mod=vendor \
    go run ./cmd/au-guard model --case refusal
```

Команда выводит один доменный JSON. Имя случая задаётся флагом `--case`, путь к
fixture можно выбрать через `--fixture`. Replay читает локальный JSONL один раз,
проверяет каждую строку и возвращает ответы по порядку. Новая модель начинает
чтение очереди с начала. Сетевой доступ и ключ для этого режима не требуются.

## Профиль HTTP

HTTP выбирается флагом `--provider http`. Оператор задаёт фиксированный HTTPS URL,
разрешённое имя хоста, модель и пользовательское сообщение. Следующая команда
приводится как шаблон. Сетевые тесты используют локальный `httptest` и
синтетические ответы.

```bash
go run ./cmd/au-guard model --provider http \
    --endpoint 'https://provider.example/v1/chat/completions' \
    --allowed-host 'provider.example' --model 'configured-model' \
    --prompt 'Кратко опиши тестовое событие'
```

Перед запуском установите `AU_GUARD_API_KEY` безопасным способом или укажите
`--key-file` с правами `0600`. При указанном файле используется его содержимое.
Ключ передаётся только в заголовке Authorization. URL с учётными данными,
query или fragment, посторонний хост, HTTP и переходы по редиректам отклоняются.
HTTP-запрос, весь цикл повторов и пауза используют общий срок до 5 секунд.
Тело ограничено 1 МиБ. Одна повторная попытка разрешена для 429, 5xx и
выбранных временных ошибок транспорта, пауза составляет 100 мс. Ошибка
формата и HTTP 400/401 завершают вызов после первой попытки.

## Поддерживаемая подвыборка

- Запрос содержит `model`, сообщения ролей `system`, `user`, `assistant`,
  `tool` и объявления `tools` типа `function`. История сохраняет ID в
  предложении ассистента, а следующее сообщение инструмента обязано иметь тот
  же `tool_call_id`.
- Профиль явно объявляет поддержку structured output. В CLI флаги
  `--supports-structured --structured` отправляют `response_format` с
  `type=json_schema`, именем `au_guard_response` и `strict=true`.
  Структурированный `final` передаётся как JSON в `message.content`.
- Принимается ровно один `choice`. `stop` даёт непустой текст или явный отказ
  в `message.refusal`. `tool_calls` допускает ровно один вызов типа `function`
  без параллельного текста или отказа. Иные причины завершения и неизвестные
  wire-поля отклоняются. Метаданные покрывают базовые поля ответа и три
  счётчика usage, расширенные поля провайдера требуют явной поддержки.
- У описания инструмента корневая схема `object` с объявленными `properties`,
  `required` и `additionalProperties:false`. Поддерживаются свойства
  `string`, `boolean`, `integer` и `number` с необязательными `description`
  и `enum`. Ссылки на схемы исключены. Схемы компилируются при регистрации,
  используются вновь при проверке аргументов объявленного инструмента и
  доступны будущему runtime. Синтаксически корректное другое имя может
  остаться предложением модели для проверки в runtime ЛР15.
- ЛР14 возвращает проверенное предложение модели в JSON. Ветвь исполнения
  инструментов добавляется в ЛР15.

### Пустое содержимое сообщения

При пустом content принимается явный отказ с finish_reason=stop или
корректный одиночный вызов с finish_reason=tool_calls. Пустой final,
tool_calls без вызова, length и content_filter отклоняются. Для каждого
варианта зафиксирован wire fixture и проверено, что HTTP-запрос один.

## Проверки

```bash
GOPROXY=off GOFLAGS=-mod=vendor go test -count=1 -v -run Lab14 \
    ./internal/cli ./internal/providers/...
GOPROXY=off GOFLAGS=-mod=vendor go test -count=1 ./...
GOPROXY=off GOFLAGS=-mod=vendor go vet ./...
bash scripts/check.sh
```
