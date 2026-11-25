# ЛР09. Аутентификация, роли и подтверждение действий

Сервер требует конфигурацию Bearer-токенов и слушает loopback. В корне проекта:

~~~bash
go run ./cmd/au-guard token init --out-dir "$HOME/.config/au_guard"
go run ./cmd/au-guard serve --addr 127.0.0.1:8080 \
  --tokens-file "$HOME/.config/au_guard/tokens.json"
~~~

Если конфигурация существует, сразу запускайте сервер. Повторная
инициализация защищена O_EXCL. В Git хранится [шаблон](../tokens.example.json)
с путями-заглушками. Каталог имеет режим 0700, файлы — 0600. Сервер загружает
конфигурацию при старте и сравнивает SHA-256 токенов через crypto/subtle.
Principal содержит actor ID и роль из доверенной конфигурации. Публичные
/healthz и /readyz сохраняют поведение ЛР08, как и серверный X-Request-ID
и лимит запросов.

| Операция POST | Reader | Operator | Administrator |
|---|---|---|---|
| /v1/events | Запрет | Да | Да |
| /v1/tools/read_artifact | Да | Да | Да |
| /v1/tools/hash_artifact | Запрет | Да | Да |
| /v1/approvals | Запрет | Да | Запрет |
| /v1/approvals/{id}/confirm | Запрет | Запрет | Да, для другого actor |
| /v1/approvals/{id}/cancel | Запрет | Запрет | Да, для неисполненной заявки |
| /v1/tools/mark_reviewed | Запрет | Да, с подтверждением для этого actor и аргументов | Запрет |

Чтение и хеширование принимают объект с полем path. Чтение возвращает
bytes в Base64. Хеширование использует фиксированный sha256sum с ограничением
размера, времени и вывода. Корень по умолчанию — testdata/artifacts, лимит — 64 КиБ.

## Цикл подтверждения

В отдельном Bash-терминале выполните команды. Функция передаёт заголовок
через stdin curl, без секрета в истории оболочки и аргументах процесса.
Выполняйте команды без трассировки shell.

~~~bash
lab_request() {
  local role=$1 route=$2 json=$3 api_token
  IFS= read -r api_token < "$HOME/.config/au_guard/$role.token" || return
  printf 'Authorization: Bearer %s\n' "$api_token" |
    curl -sS -i --header @- -H 'Content-Type: application/json' \
      --data "$json" "http://127.0.0.1:8080$route"
}

args='{"event_id":"evt-007","resolution_code":"investigated"}'
lab_request operator /v1/approvals \
  '{"tool":"mark_reviewed","arguments":'"$args"'}'
~~~

Ответ 201 показывает pending, ID, actor, tool, arguments, digest и expires_at.
Администратор проверяет actor, действие и аргументы в ответе на создание.
В пределах двух минут он подтверждает этот ID отдельным запросом с admin
credential. Затем исходный оператор выполняет действие с теми же аргументами.

~~~bash
read -rp 'ID заявки: ' approval_id
lab_request admin "/v1/approvals/$approval_id/confirm" '{}'
lab_request operator /v1/tools/mark_reviewed \
  '{"approval_id":"'"$approval_id"'","arguments":'"$args"'}'
lab_request operator /v1/tools/mark_reviewed \
  '{"approval_id":"'"$approval_id"'","arguments":'"$args"'}'
~~~

Подтверждение и исполнение возвращают 200, повторное исполнение — 409.
Сервер вычисляет digest из метки au_guard/mark_reviewed/v1 с переводом
строки и JSON типизированной структуры. При исполнении проверяются actor,
tool, digest, статус и срок. Порядок полей и пробелы не влияют на digest.
Аудит содержит request_id, actor_id, role, tool, outcome и approval_id.
Значение токена, его хеш, Authorization, аргументы и их digest в аудит
не попадают.

## Защитные проверки

| Сценарий | HTTP |
|---|---|
| Authorization отсутствует, некорректен или повторяется | 401 |
| Reader вызывает hash_artifact или ingest | 403 |
| Запрос содержит поле role, executable, confirmer_id или hash | 400 |
| Прямой mark без approval | 403 |
| Другой actor использует заявку или меняет event_id / resolution_code | 403 |
| Тот же actor пытается подтвердить свою заявку | 403 |
| Подтверждение повторяется или заявка уже использована | 409 |
| Достигнута граница TTL | 410 |
| Два конкурентных исполнения | Один 200, один 409 и одна запись ReviewLog |

~~~bash
go test -v -count=1 -run 'TestLab09' ./internal/httpapi
go test -v -count=1 -run TestRoleMatrix ./internal/policy
CGO_ENABLED=1 go test -race -count=1 ./...
go vet ./...
./scripts/check.sh
~~~

## Дополнительное задание. Отмена заявки

Администратор отправляет POST /v1/approvals/{id}/cancel с пустым объектом.
Пока срок не истёк, заявка в pending или confirmed переходит в конечное состояние canceled.
Ответ 200 содержит canceled_by из доверенного Principal. Отмена, подтверждение
и исполнение используют один mutex. После отмены последующие
подтверждение, исполнение и повтор отмены возвращают 409. Если первым прошло
исполнение, отмена тоже возвращает 409 и запись ReviewLog сохраняется. При
истечении срока до отмены сервер возвращает 410. После успешной отмены запись
остаётся canceled и по истечении исходного срока. Аудит сохраняет операцию,
администратора, ID заявки и код результата.

~~~bash
lab_request admin "/v1/approvals/$approval_id/cancel" '{}'
lab_request operator /v1/tools/mark_reviewed \
  '{"approval_id":"'"$approval_id"'","arguments":'"$args"'}'
CGO_ENABLED=1 go test -race -v -count=1 -run '^TestLab09Cancel' ./internal/httpapi
~~~

Для запуска примера создайте новую заявку и подтвердите её. Вызовите отмену до
исполнения. Ожидаются 200 с canceled и затем 409 на исполнение оператором.

## Контракт для ЛР10

Approvals и ReviewLog хранятся в памяти одного процесса. Один mutex
защищает повторную проверку binding, запись ReviewLog и переход
confirmed → consumed. Событие и исходное решение сохраняются.
Для ЛР10 надо перенести проверки, переход и запись ReviewLog в одну
транзакцию SQLite. Хранилище должно сохранять actor, confirmer, tool,
digest, expires_at, status, включая canceled, и canceled_by. Нужна уникальность исполнения
по approval_id после рестарта и при нескольких экземплярах сервиса.
