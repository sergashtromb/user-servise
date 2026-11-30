package test

import "testing"

// SPEC SetOperationContext
// Что это и что делает? — interceptor AuthInterceptor.SetOperationContext из auth_interceptor.go,
// который извлекает из gRPC metadata входящего контекста три поля:
// x-real-ip (Ip), x-user-agent (Agent), x-device-id (DeviceId).
// Извлекает traceId из контекста (ключ domain.TraceKey, fallback = "").
// Создаёт OperationContext с извлечёнными полями и записывает его в новый контекст
// под ключом domain.OperCtxKey.
// Если metadata отсутствуют или любое из трёх полей пустое — возвращает ErrDontHaveMetadata.
// После заполнения OperationContext вызывает handler(newCtx, req) с новым контекстом.
//
// Tests:
//
//	operation_context_from_metadata              — все три поля metadata присутствуют (x-real-ip, x-user-agent, x-device-id);
//	                                                OperationContext создан с корректными значениями, handler вызван с новым контекстом
//	operation_context_missing_ip                 — x-real-ip отсутствует в metadata; возвращается ErrDontHaveMetadata, handler не вызван
//	operation_context_missing_agent              — x-user-agent отсутствует в metadata; возвращается ErrDontHaveMetadata, handler не вызван
//	operation_context_missing_device_id          — x-device-id отсутствует в metadata; возвращается ErrDontHaveMetadata, handler не вызан
//	operation_context_no_metadata                — контекст без metadata; возвращается ErrDontHaveMetadata
//	operation_context_trace_id_from_context      — traceId извлечён из контекста и сохранён в OperationContext.TraceId
//	operation_context_trace_id_missing           — traceId отсутствует в контексте; OperationContext.TraceId = ""
//	operation_context_stored_in_context          — OperationContext сохранён в новом контексте под ключом domain.OperCtxKey
//	operation_context_handler_receives_new_ctx   — handler вызывается с новым контекстом, содержащим OperationContext
//	operation_context_empty_string_fields        — пустая строка в любом из трёх полей рассматривается как отсутствие и возвращает ErrDontHaveMetadata
func TestSetOperationContext(t *testing.T) {

}
