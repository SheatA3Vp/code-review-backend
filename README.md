# Code Review Backend

HTTP-сервис на Go для статической проверки Python-файлов. Возвращает боту результат проверки синтаксиса, замечания по стилю, метрики функций и оценку AI-авторства из модели ONNX.

## Запуск

Нужны Go 1.23 или новее и компилятор C для CGO. На Ubuntu можно использовать GCC из пакета `build-essential`, на Windows — MinGW-w64. Бэкенд работает без установленного Python.

Из корня репозитория запусти сервер.

```bash
go run ./cmd/server
```

Для AI-оценки скачай [ONNX Runtime 1.22.0](https://github.com/microsoft/onnxruntime/releases/tag/v1.22.0) для своей ОС и архитектуры. Бэкенд автоматически ищет библиотеку в путях системного загрузчика. Если она распакована в другой каталог, задай абсолютный путь через `CODE_REVIEW_ONNX_RUNTIME_LIBRARY`.

На macOS и Linux:

```bash
export CODE_REVIEW_ONNX_RUNTIME_LIBRARY="/абсолютный/путь/к/библиотеке"
go run ./cmd/server
```

На Windows в PowerShell:

```powershell
$env:CODE_REVIEW_ONNX_RUNTIME_LIBRARY = "C:\onnxruntime\lib\onnxruntime.dll"
go run ./cmd/server
```

При запуске бэкенд скачивает `hurdle.onnx` из [последнего стабильного релиза модели](https://github.com/HYG0/Code-Review-Assistant/releases/latest/download/hurdle.onnx) и сохраняет его в локальный кэш после проверки совместимости. Если загрузка или проверка завершилась ошибкой, сервер пробует открыть модель из кэша. Если библиотека ONNX Runtime или пригодная модель недоступна, сервис пишет предупреждение и продолжает выдавать статические отчёты.

Чтобы использовать конкретный локальный файл, задай `CODE_REVIEW_MODEL_PATH`. Тогда бэкенд открывает этот файл напрямую.

| Переменная | Значение по умолчанию |
| --- | --- |
| `HTTP_ADDR` | `127.0.0.1:8080` |
| `CODE_REVIEW_MODEL_CACHE_DIR` | `code-review-backend` внутри каталога кэша пользователя (`os.UserCacheDir()`) |
| `CODE_REVIEW_MODEL_PATH` | Пустое значение включает загрузку из GitHub Releases |
| `CODE_REVIEW_ONNX_RUNTIME_LIBRARY` | `onnxruntime.dll` на Windows, `libonnxruntime.so` на Ubuntu и других Linux или `libonnxruntime.dylib` на macOS |

Для подключения бота задай ему полный адрес `CODE_REVIEW_API_URL=http://127.0.0.1:8080/api/v1/analyses`, если он запущен на том же компьютере.

## Проверка

```bash
go test ./...
curl -fsS http://127.0.0.1:8080/health
curl -fsS http://127.0.0.1:8080/api/v1/analyses \
  -H 'Content-Type: application/json' \
  -d '{"filename":"example.py","language":"python","source":"print(1)"}'
```

Для интеграционного теста с моделью укажи её путь. Библиотека берётся из `CODE_REVIEW_ONNX_RUNTIME_LIBRARY` или из путей поиска загрузчика.

```bash
CODE_REVIEW_TEST_MODEL_PATH="/абсолютный/путь/к/hurdle.onnx" \
go test ./internal/httpapi -run TestONNXReport -v
```

Контракт и устройство сервиса описаны в [API](docs/api.md) и [архитектуре](docs/architecture.md).
