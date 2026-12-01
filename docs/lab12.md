# ЛР12. Fuzzing, профилирование и наблюдаемость

## Корпуса и воспроизводимость

Обычный go test выполняет seed corpora. Для длительного перебора запускайте
цели последовательно. Рабочие базы, внешние сервисы и произвольная файловая
система в fuzz-проверках не участвуют.

~~~bash
GOPROXY=off go test ./internal/httpapi -run='^$' -fuzz='^FuzzEventDecode$' -fuzztime=15s -parallel=2
GOPROXY=off go test ./internal/tools -run='^$' -fuzz='^FuzzMarkReviewedArgs$' -fuzztime=15s -parallel=2
GOPROXY=off go test ./internal/tools -run='^$' -fuzz='^FuzzReadArtifactPath$' -fuzztime=15s -parallel=2
~~~

FuzzEventDecode проверяет тот же декодер с лимитом 1 MiB, который использует
HTTP. FuzzMarkReviewedArgs запускает только разбор и ValidateArgs.
FuzzReadArtifactPath использует временные безопасные файлы и проверяет
отказ при выходе из os.Root и превышении 64 KiB.

Seed invalid-utf8 воспроизвёл прежнее принятие события после замены
некорректного байта. Проверка UTF-8 теперь выполняется до декодирования,
seed сохранён. Исторический вывод, три ограниченных прогона и итоговые
проверки находятся в evidence/lab12/.

## Benchmark и heap profile

BenchmarkDecodeEvent использует фиксированный корректный JSON и тот же
декодер. После профилирования отказались от второго Decode в проверке
остатка ввода. Проверяются точное окончание объекта, ASCII-пробелы JSON,
лимит и неизвестные поля. На пяти измерениях медиана изменилась с
2548 до 2686 ns/op, аллокации с 14 до 13, объём с 1120 до 1104 B/op.
Выигрыш в памяти наблюдался, ускорение по времени не подтверждено.
В обоих alloc_space-профилях наибольшая доля пришлась на Decoder.refill.
Суммарные MB разных профилей зависят от числа итераций и напрямую не сравниваются.

~~~bash
GOPROXY=off go test ./internal/httpapi -run='^$' -bench='^BenchmarkDecodeEvent$' -benchmem -count=5
~~~

## Корреляция и локальный pprof

В JSON stderr request_id создаётся для каждого запроса. Для принятого
события отдельный run_id доступен в контексте и X-Run-ID. Пара ID одинакова
в pipeline_start и pipeline_finish/pipeline_failure. Ранний отказ не
создаёт run. Журнал использует категории bad_json, denied, db_unavailable,
timeout и internal. Текст события, токен, Authorization и сырые ошибки в
эти записи не попадают.

Обычный запуск API оставляет диагностику выключенной. Для локальной
диагностики добавьте к обычной команде serve --debug-addr 127.0.0.1:6060:

~~~bash
curl -fsS http://127.0.0.1:6060/debug/pprof/
go tool pprof -top http://127.0.0.1:6060/debug/pprof/heap
~~~

Другие адреса отклоняются. На API-порту этот путь возвращает 404 даже
при включённой диагностике. Приватный mux использует runtime/pprof для
формирования стандартных профилей без регистрации на DefaultServeMux.
Лимит CPU-запроса составляет 1–5 секунд. Оба слушателя закрываются в
одном ограниченном Shutdown. Запуск и корреляция проверены на собранном
CLI, отдельные тесты закрывают изоляцию и отказ внешним адресам.

~~~bash
GOPROXY=off go test ./...
GOPROXY=off CGO_ENABLED=1 go test -race ./...
GOPROXY=off go vet ./...
./scripts/check.sh
~~~

## Дополнительное задание. CPU profile декодера

~~~bash
tmp=$(mktemp -d)
GOPROXY=off CGO_ENABLED=1 go test ./internal/httpapi -run='^$' \
  -bench='^BenchmarkDecodeEvent$' -benchmem -benchtime=5s -count=1 \
  -o "$tmp/httpapi.test" -cpuprofile="$tmp/cpu.pprof"
go tool pprof -top "$tmp/httpapi.test" "$tmp/cpu.pprof"
go tool pprof -top -cum "$tmp/httpapi.test" "$tmp/cpu.pprof"
rm -- "$tmp/httpapi.test" "$tmp/cpu.pprof"
rmdir -- "$tmp"
~~~

В замере длительностью 5,94 с суммарно набралось 6,65 с samples.
Наибольшее собственное время у runtime.futex: 2,38 с (35,79 %).
Это системный примитив ожидания и пробуждения потоков, который
использует рантайм Go. Значение относится ко всему тестовому процессу.
Оно включает работу рантайма и не показывает причину блокировки
конкретного вызова декодера. В накопительном профиле путь decodeEvent
составил 72,78 %, включая вызываемые им функции. Суммарные samples
могут превышать длительность записи при исполнении нескольких потоков.
Результат относится к одной ВМ, одной короткой записи и одному
фиксированному JSON. Он не описывает нагрузку работающего HTTP-сервера.

Вывод сохранён в evidence/lab12/cpu-top.txt и cpu-cumulative.txt.
