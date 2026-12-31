# Вендорная OpenAPI-спецификация kretto HTTP API

`openapi.yaml` — точная копия файла `api/openapi/openapi.yaml` из основного проекта kretto
(`~/go/src/kretto`, модуль `kretto`). Там она генерируется
`make openapi` из таблицы операций `tools/openapi/spec.go` и защищена сторожами
(`web/openapi_test.go`, `tools/openapi/schema_test.go`).

## Зачем копия

- `internal/kretto/oapi/kretto.gen.go` генерируется из этой копии (`oapi-codegen`): типы и клиент
  не пишутся руками — так предписывает `docs/openapi.md` в kretto («вендоринг спеки + oapi-codegen»).
- Сборка и тесты kretto-mcp не зависят от соседнего репозитория.

## Когда обновлять

Когда в kretto меняется HTTP API: спека там обновляется тем же изменением (`make openapi`,
`make openapi-check`). После этого здесь:

```bash
cp ../kretto/api/openapi/openapi.yaml api/openapi/openapi.yaml
go tool oapi-codegen -config oapi-codegen.yaml api/openapi/openapi.yaml
go build ./... && go vet ./... && go test ./...
```

Если генерация изменила используемые типы (например, `ExecutionResultResponse`) — поправить
обёртку `internal/kretto` и инструменты в `main.go` под новый контракт.

Проверка, что копия не отличается от оригинала (когда репозитории рядом):

```bash
cmp api/openapi/openapi.yaml ../kretto/api/openapi/openapi.yaml
```
