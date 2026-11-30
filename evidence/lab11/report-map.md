# Карта проверок ЛР11

| Гарантия | Тест | Наблюдаемый эффект |
|---|---|---|
| Проверенный Event доходит до Ingestor | TestIngestHandlerContract | HTTP 200 и один вызов. Для неверного ввода вызовов нет. |
| Запрос соответствует JSON-контракту | TestRejectsSecondJSONValue | HTTP 400, обработчик события не вызван. |
| Права определяет доверенный Principal | TestRoleMatrix, TestBearerMiddleware | Reader получает отказ. Actor и роль берутся из записи токена. |
| Request ID связывает ответ с аудитом | TestIngestHandlerContract | ID совпадает с журналом. Поля message и Authorization отсутствуют. |
| Заявка привязана к вызову | TestApprovalBinding, TestApprovalCannotChangeArguments | Подмена или истечение дают deny. Строки действия нет. |
| Событие и аудит фиксируются атомарно | TestEventAndAuditRollbackTogether | После сбоя в таблицах events, decisions и audit ноль строк. |
| Повтор сохраняет итог после ошибки и рестарта | TestIdempotencyRejectsChangedPayload, TestApprovalAndReplayRestart | Сбой откатывает эффект и ключ. Точный повтор возвращает те же байты, изменённый вызывает конфликт. |
| Параллельные запросы создают один эффект | TestConcurrentApprovalAppliesOnce, TestConcurrentIdempotencyKeyAppliesOnce | Apply вызван один раз. После открытия базы остаётся одна строка эффекта. |
