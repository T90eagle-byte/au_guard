package httpapi

// Контрольный список ЛР11, имя теста и наблюдаемое состояние:
//
//   - Невалидный Event: TestIngestHandlerContract/severity, вызовов Ingestor нет.
//   - Незнакомое поле и второй JSON-объект: TestIngestHandlerContract/unknown_field
//     и TestRejectsSecondJSONValue, HTTP 400, вызовов Ingestor нет.
//   - Лимит тела: TestIngestHandlerContract/body_limit, HTTP 413, вызовов нет.
//   - Reader без write: TestRoleMatrix и TestIngestHandlerContract/reader_cannot_write,
//     отказ в policy и HTTP 403 без вызовов Ingestor.
//   - Роль из Principal: authn.TestBearerMiddleware и reader_cannot_write,
//     actor и role из доверенной записи вопреки полю role в JSON.
//   - Подмена аргументов: store.TestApprovalCannotChangeArguments и TestApprovalBinding,
//     запись остаётся confirmed, эффект и ключ отсутствуют, audit содержит deny.
//   - Разные actor/confirmer: store.TestApprovalExactArgumentsAndConsumedRepeat,
//     self-confirm отклоняется, другой actor записывается как confirmer.
//   - Повтор consumed: store.TestApprovalExactArgumentsAndConsumedRepeat,
//     повтор отклонён, одна строка review_actions.
//   - Срединный сбой RecordEvent: store.TestEventAndAuditRollbackTogether/audit_failure,
//     ноль events, decisions и audit после снятия триггера.
//   - Точный повтор ключа: store.TestIdempotencyRejectsChangedPayload
//     и TestConcurrentIdempotencyKeyAppliesOnce, равные байты, Replayed=true, одна запись эффекта.
//   - Изменённый ключевой запрос: store.TestIdempotencyRejectsChangedPayload,
//     ErrIdempotencyConflict, число side_effects остаётся равным одному.
//   - Санитизация отказа: TestIngestHandlerContract/reader_cannot_write,
//     Request ID совпадает, в JSON-журнале нет message и Authorization.
