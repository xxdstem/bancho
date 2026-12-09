# bancho

Private osu! server на Go: прежний протокол stable и модуль osu!lazer с общей базой пользователей и карт Ripple.

Сабмит сольных скоров lazer доступен с модом Classic (`CL`). Лидерборды карт объединяют лучшие результаты stable из `scores` и новые результаты lazer по классическим очкам. Поддерживаются глобальный топ, страна, друзья, моды и личная позиция.

Настройка, подключение клиента, поддерживаемые функции и ограничения: [docs/lazer.md](docs/lazer.md).

```powershell
go build -o bancho.exe .
.\bancho.exe -config config.json
```

Шаблон настроек — [config.example.json](config.example.json). DSN и OAuth-секрет можно передать через `BANCHO_DSN` и `BANCHO_LAZER_CLIENT_SECRET`. Локальный `config.json`, данные и credentials не входят в Git.

Логи запросов и авторизации дописываются в `data/bancho.log`. Для входа `test` / `test` без БД включите `lazer.test_auth_enabled`; в шаблоне этот флаг выключен. В текущем локальном конфиге тестовый вход включён, HTTPS настроен на порт 443.

```powershell
go test ./...
go vet ./...
```
