# osu!lazer

К существующему Go-серверу добавлен модуль `lazer`. Stable продолжает обслуживаться прежним обработчиком; запросы OAuth, `/api/v2/` и `/signalr/` направляются в новый модуль.

Модуль поддерживает вход, сольную игру, социальные функции и лидерборды Classic. Multiplayer, расчёт PP для результатов lazer, регистрация и загрузка реплеев пока отсутствуют. Протокол проверен серверными тестами и запросами к существующей базе.

## Что работает

| Возможность | Реализация |
| --- | --- |
| Вход | OAuth password grant, обычный пароль существующего stable-аккаунта; `bcrypt(MD5(password))`, в том числе `$2y$` |
| Сессии | Непрозрачные случайные access/refresh-токены, час действия access, 30 дней refresh, ротация и отзыв |
| Пользователи | Существующие ID и имена, профили, статистика osu/taiko/fruits/mania из `users_stats` |
| Аватарки | `https://a.ppy.sh/{USERID}` в профилях, чате и лидербордах; адрес `a.ppy.sh` направлен на `95.216.193.66` через hosts |
| Карты | Существующие ID, beatmapset ID и MD5; поиск, наборы и отдельные сложности |
| Загрузка карт | Локальные `<beatmapset_id>.osz` или настроенный HTTP(S)-источник архивов |
| Сольные результаты | Сабмит с модом Classic (`CL`), привязка play token к аккаунту, карте и режиму, история recent и просмотр результата |
| Лидерборды карт | Лучший результат игрока из stable и lazer по классическим очкам, четыре режима, глобальный топ, страна, друзья, точная комбинация модов и пагинация |
| Друзья и избранное | Чтение из stable, локальные изменения для lazer; блокировки и настройки также локальные |
| Чат | Публичные каналы из `bancho_channels`, вступление/выход, история в памяти, сообщения через polling и WebSocket |
| Metadata | SignalR negotiation, MessagePack/JSON, присутствие и статусы пользователей/друзей |
| Spectator | SignalR MessagePack, начало/конец игры, передача кадров, уведомление об обработанном результате; API V1 и V2 |

Публичный чат lazer отдельный от чата stable. История чата, подписки и присутствие не переживают перезапуск. Spectator передаёт кадры вживую и хранит до 8 MiB / 4096 пакетов одной игры для подключения в середине игры. После превышения этого буфера новое подключение ожидает следующую игру. Скачиваемые `.osr` не формируются.

### Сабмит Classic

Выберите мод `CL` перед сольной игрой. В настройках клиента выберите `Score display mode` → `Classic`, чтобы видеть классические очки во время игры. Сервер проверяет наличие `CL` в запросе на сохранение и отклоняет ScoreV2.

Из штатного запроса lazer сервер берёт `total_score` и `maximum_statistics` и рассчитывает `classic_total_score` по формуле отображения Classic. Для результатов stable лидерборд использует исходные очки ScoreV1 из Ripple. Клиент отправляет суммарные judgements, а точный пересчёт ScoreV1 требует последовательности игровых событий. [Формула Classic в исходниках lazer](https://github.com/ppy/osu/blob/bb3e5591908d2525f544d7e8968f84f6f248ec1b/osu.Game/Scoring/Legacy/ScoreInfoExtensions.cs)

Пройденные карты с лидербордом и stable-совместимыми модами со стандартными настройками получают `ranked=true` и участвуют в топе карты. Скоры с модами, которых нет в stable, или с изменёнными настройками доступны в recent и по ID. Failed-результаты включаются в recent параметром `include_fails=1`. Для скоров lazer `pp=null` и `has_replay=false`. Панель Overall Ranking обновляет профиль по уведомлению `UserScoreProcessed` после ответа на сабмит.

### Лидерборды карт

- `GET /api/v2/beatmaps/{id}/scores?mode=osu&type=global&limit=50` возвращает `scores`, полный `score_count` и `user_score` с позицией текущего игрока, в том числе если его нет на запрошенной странице.
- Клиенты, использующие `/api/v2/beatmaps/{id}/solo-scores`, получают тот же лидерборд.
- `type=country` ограничивает выдачу страной текущего пользователя, `type=friend` / `friends` — им самим и его друзьями с учётом локальных изменений. Командные таблицы `type=team` пока не поддержаны.
- `mods[]=HD&mods[]=DT` выбирает точную комбинацию. Отсутствие фильтра включает все комбинации. `mods[]=NM` и `mods[]=CL` выбирают Classic без дополнительных модов. Поддерживаются соответствующие stable-моды, включая NC/PF и их неявные DT/SD-биты.
- `legacy_only=1` ограничивает выдачу результатами stable.
- `limit` — от 1 до 100, `offset` — от 0 до 100000. При равном числе очков первым стоит более ранний ID.
- `GET /api/v2/beatmaps/{id}/scores/users/{user_id}` возвращает личный результат с позицией. `GET /api/v2/scores/{id}` открывает результат stable или lazer.

Из `scores` читаются stable-результаты с `completed=3` и `special=0` для активных игроков. Relax, Autopilot, Autoplay и Cinema исключаются. Карточка stable-результата содержит `CL` и исходные очки в `legacy_total_score`. Поле `total_score` строится обратным преобразованием Classic для отображения в lazer. Сервер объединяет лучшие stable- и lazer-результаты по классическим очкам перед разбиением на страницы. Для каждого игрока учитывается один скор на текущей версии карты.

Лог `lazer.leaderboard` показывает карту, режим, область выдачи и количество результатов.

Поиск поддерживает обычный текст через существующий FULLTEXT-индекс, режим и категории `any`, `ranked`, `approved`, `qualified`, `loved`, `pending`, `wip`, `graveyard`, `leaderboard`. Пагинация идёт по beatmapset ID по возрастанию; `cursor` совместим с клиентом. Сортировки, жанры, языки, фильтры сыгранных карт и расширенный синтаксис поиска osu! пока не реализованы. В legacy-таблице также нет числа кругов/слайдеров/спиннеров и дат ranked/submitted, поэтому эти данные не выдумываются.

`GET /api/v2/rooms` возвращает пустой список. Создание комнат, `/signalr/multiplayer` и скачивание replay возвращают `501`. Личные и групповые сообщения не реализованы. Пустые уведомления и сезонные фоны обеспечивают соответствующие начальные запросы клиента; новостей, web-профилей и beatmap submission service здесь нет.

## База и локальное хранение

Для данных stable модуль lazer использует `SELECT` из `users`, `users_stats`, `beatmaps`, `scores`, `users_relationships`, `favourite_beatmaps` и `bancho_channels`.

Профили lazer используют обложку из `users_stats.background` и миниатюру из `cover_small` при отсутствии основного изображения. Относительные пути к стандартным обложкам разрешаются на `https://osugatari.ru`.

При `lazer.store_scores_in_ripple=true` сервер сохраняет Classic-скоры в отдельную таблицу `bancho_lazer_scores` в базе из DSN. Нужны права `SELECT` и `INSERT` для этой таблицы, а для её создания при первом запуске требуется `CREATE`. Ответ на успешный сабмит отправляется после записи в MySQL. Повтор того же `PUT` возвращает исходный результат с тем же ID.

При включении сервер переносит сохранённые Classic-скоры из `lazer.state_file` одной транзакцией с сохранением ID. Записи удаляются из файла после фиксации транзакции. Сделайте копию файла перед миграцией и включите `bancho_lazer_scores` в резервное копирование базы.

`lazer.state_file` (по умолчанию `data/lazer-state.json`) хранит сессии, игровые токены, настройки, друзей и избранное для одного процесса сервера. Сохранение заменяет файл атомарно после `Sync`. При выключенной записи в Ripple файл также хранит до 100 000 результатов. В режиме записи в Ripple результаты виртуального тестового аккаунта и скоры старого формата до появления Classic остаются в файле.

Статусы Ripple переводятся в API osu! по схеме `2→ranked`, `3→approved`, `4→qualified`, `5→loved`, `1→pending`, `<=0→graveyard`. `avg_accuracy_*` возвращается в процентах. Доступ к аккаунту требует обоих обычных битов privileges (`privileges & 3 == 3`).

`lazer.ranking_redis_address` задаёт адрес Redis для глобального и странового места в профиле и на панели Overall Ranking. Сервер читает `ZREVRANK` из `ripple:leaderboard:<режим>` и `ripple:leaderboard:<режим>:<страна>`. Для отсутствующего места API возвращает `null`. При обрыве туннеля профиль продолжает загружаться с доступной статистикой. Если адрес не задан, место оценивается по PP в MySQL.

## Запуск

Нужен Go 1.19 или новее (минимум зависимости MessagePack). Проверено с Go 1.23.6; в текущем workspace он доступен как `.tools\go\bin\go.exe`. Эта временная установка не входит в Git.

Для нового окружения скопируйте `config.example.json` в `config.json`, укажите DSN и секрет клиента. Подготовленный `config.local.json` использует аккаунты Ripple, запись Classic-скоров в MySQL и HTTPS на `127.0.0.1:443` с `public_url=https://osu.ppy.sh`.

```powershell
# Для нового окружения, если config.json ещё не настроен:
Copy-Item config.example.json config.json
$env:BANCHO_DSN = 'readonly_user:YOUR_PASSWORD@tcp(127.0.0.1:3306)/ripple?charset=utf8mb4&timeout=5s&readTimeout=30s'
$env:BANCHO_LAZER_CLIENT_SECRET = 'YOUR_RANDOM_CLIENT_SECRET'

go build -o bancho.exe .
.\bancho.exe -config config.json
```

Для подготовленного локального окружения передайте DSN в `BANCHO_DSN` и запустите `.\bancho.exe -config config.local.json`. DSN и секрет OAuth можно указать в конфиге. Значения из `BANCHO_DSN` и `BANCHO_LAZER_CLIENT_SECRET` имеют приоритет.

Пример слушает `127.0.0.1:8080`, API — `http://localhost:8080`. `GET /healthz` возвращает `{"status":"up"}`. Для внешнего адреса измените `listen_address` и `lazer.public_url`; `public_url` задаёт адрес, видимый клиенту. `tls_cert_file` / `tls_key_file` включают TLS. Старая пара `cuttingedge.crt` / `cuttingedge.key` также подхватывается, если новые TLS-поля пусты. Без явного адреса используется `port`, затем 443 с сертификатами или 8080 без них.

Чтобы запускать только прежний stable-сервер, задайте `lazer.enabled=false` либо уберите секцию `lazer`.

### Логи авторизации

`log_file` задаёт файл логов; по умолчанию это `data/bancho.log`. Новые сообщения дописываются и также выводятся в консоль. Посмотреть входящие запросы и результат входа:

```powershell
Get-Content .\data\bancho.log -Tail 60 -Wait
```

`http.begin` / `http.end` содержат метод, hostname, путь, адрес клиента, TLS/SNI, HTTP-статус и длительность. `lazer.auth.attempt` / `lazer.auth` дополнительно содержат `request_id`, grant type, OAuth client ID, имя/ID пользователя, источник (`test` / `database`), результат и причину. `X-Request-ID` возвращается в ответе для сопоставления событий.

Типичные причины: `client_id_mismatch`, `client_secret_mismatch`, `password_mismatch`, `account_not_found`, `account_restricted`, `invalid_or_expired_bearer_token`, `account_repository_error`, `token_storage_error`. Пароли, OAuth client secret, access/refresh-токены, Cookie, тела запросов/ответов и query string не записываются. Ошибки TLS handshake также попадают в файл: если клиент не доверяет сертификату, HTTP-запроса и события OAuth ещё не будет.

### Тестовый вход без БД

```json
{
  "lazer": {
    "enabled": true,
    "test_auth_enabled": true
  }
}
```

Это фрагмент существующего конфига; остальные поля OAuth, URL и хранилища сохраняются. При `test_auth_enabled=true` доступен аккаунт **`test` / `test`** с ID `2147483646`. Он существует только в процессе Go: вход, `/me`, статистика четырёх режимов, друзья/избранное, начальный чат и metadata не обращаются к MySQL. Refresh, отзыв токена и сохранение настроек используют обычное локальное хранилище. OAuth client ID/secret по-прежнему проверяются.

Если DSN пуст либо подключение к MySQL не удалось, сервер с включённым тестовым входом всё равно запускается. В режиме без БД каталог карт пуст, а stable возвращает `503`. Если БД доступна, обычные аккаунты и карты продолжают читаться из неё. Для полного запуска без подключения к MySQL установите `dsn` в пустую строку и уберите `BANCHO_DSN` из окружения.

Флаг по умолчанию выключен. `test_auth_enabled=false` полностью убирает виртуальный аккаунт; если в MySQL есть пользователь с именем `test`, он снова проверяется по своему настоящему паролю. При включённом флаге это имя зарезервировано за тестовым аккаунтом lazer.

Архивы размещаются в `lazer.beatmap_directory` под именами `12345.osz`. Если архива нет локально, `download_base_url` используется как `<base>/<set_id>`; это должен быть источник публичных архивов без авторизации. Authorization и Cookie клиента ему не передаются, в том числе при редиректе. Если оба источника недоступны, сервер явно возвращает `503`. Одних метаданных MySQL недостаточно для получения `.osz`.

## Подключение клиента

В проверенной версии [ppy/osu](https://github.com/ppy/osu) аналога `-devserver <domain>` нет: адреса задаются классами `EndpointConfiguration`, а выбор development/production зависит от `UseDevelopmentServer`. Возможны собственная сборка с изменёнными адресами или переадресация обычного клиента через hosts и доверенный TLS-сертификат. Последний вариант пока не проверялся настоящим клиентом и требует дополнительной настройки сервера, описанной ниже. Официальный процесс разработки: [Testing web server full stack with osu!](https://github.com/ppy/osu/wiki/Testing-web-server-full-stack-with-osu%21).

### Собственная сборка

1. Скопируйте [DevelopmentEndpointConfiguration.cs.example](client/DevelopmentEndpointConfiguration.cs.example) в `osu.Game/Online/DevelopmentEndpointConfiguration.cs` вашего checkout osu!.
2. Передайте тот же OAuth-секрет, ID клиента и URL, что на сервере. Для подготовленного `config.json` в PowerShell:

   ```powershell
   $serverConfig = Get-Content 'C:\Users\webdew2\bancho\config.json' -Raw | ConvertFrom-Json
   $env:BANCHO_LAZER_URL = $serverConfig.lazer.public_url
   $env:BANCHO_LAZER_CLIENT_ID = $serverConfig.lazer.oauth_client_id
   $env:BANCHO_LAZER_CLIENT_SECRET = $serverConfig.lazer.oauth_client_secret
   $env:OSU_INSECURE_REQUESTS = '1' # Только для локального HTTP.
   ```

3. В checkout osu! установите SDK по его `global.json` и запускайте `dotnet run --project osu.Desktop --configuration Debug`. Debug выбирает `DevelopmentEndpointConfiguration`. Для Release необходимо явно выбрать его в `OsuGameBase.CreateEndpoints()`.
4. Войдите с логином и обычным паролем своего stable-аккаунта.

Шаблон включает spectator, metadata и liveness. Multiplayer-адрес указан для будущей реализации; до её появления клиент может писать в лог о недоступном multiplayer hub.

### Обычный клиент через hosts и TLS

В [ProductionEndpointConfiguration.cs](https://github.com/ppy/osu/blob/bb3e5591908d2525f544d7e8968f84f6f248ec1b/osu.Game/Online/ProductionEndpointConfiguration.cs) основной API расположен на `https://osu.ppy.sh`, а realtime — на `https://spectator.osu.ppy.sh`. Для локального сервера можно направить эти имена в loopback:

```text
127.0.0.1 osu.ppy.sh
127.0.0.1 spectator.osu.ppy.sh
95.216.193.66 a.ppy.sh
```

Аватарки клиент загружает напрямую с `https://a.ppy.sh/{USERID}`. Это имя проходит проверку доверенных доменов lazer. На `95.216.193.66` используется предоставленный `ce.crt`, уже установленный в доверенные хранилища Windows. Настройку hosts можно повторить из PowerShell с правами администратора:

```powershell
powershell.exe -NoProfile -ExecutionPolicy Bypass -File .\scripts\Set-LazerAvatarHost.ps1
```

Скрипт меняет только запись `a.ppy.sh`, сохраняет остальные имена и создаёт резервную копию hosts в `data/backups`.

Для этого варианта дополнительно нужны:

- HTTPS на порту 443, напрямую либо через reverse proxy перед текущим Go-сервером.
- Сертификат с обоими именами в SAN и доверенная клиентом цепочка CA. Один wildcard `*.ppy.sh` не покрывает `spectator.osu.ppy.sh`.
- `lazer.public_url=https://osu.ppy.sh`, чтобы WebSocket-адрес уведомлений также использовал доступный клиенту HTTPS-origin.
- OAuth client ID и secret из production-конфигурации конкретной версии клиента вместо сгенерированного секрета для своей сборки.
- Сервер принимает и `/spectator`, `/metadata`, `/multiplayer`, и прежние `/signalr/...`, включая `/negotiate`. Псевдонимы обрабатываются внутри процесса с сохранением WebSocket Upgrade и query string. Дополнительная перезапись путей reverse proxy не нужна. Поддержки multiplayer это не добавляет.

Дополнительный домен `bss.ppy.sh` используется для отправки карт; этот сервис не реализован. Публичные assets/preview можно оставить на исходных адресах. Переадресация hosts применяется ко всей системе, включая браузер и stable. В проверенном `osu-framework` используется стандартный `SocketsHttpHandler`; отдельного certificate pinning в просмотренном коде HTTP-запросов не обнаружено. Это основание ожидать работу доверенного локального CA, но не результат проверки готового клиента.

### Генерация и установка локального сертификата

Генератор `scripts/New-LazerCertificate.ps1` создаёт локальный root CA (1825 дней) и подписанный им серверный сертификат (397 дней). SAN включает `osu.ppy.sh`, `spectator.osu.ppy.sh`, `localhost` и `127.0.0.1`. Нужен OpenSSL, например из Git for Windows. Запуск из корня проекта:

```powershell
powershell.exe -NoProfile -ExecutionPolicy Bypass -File .\scripts\New-LazerCertificate.ps1
```

`-ExecutionPolicy Bypass` применяется только к этому запуску PowerShell. Генератор пишет файлы в `data/tls`, проверяет цепочку и имена и выводит thumbprint корневого сертификата. Он не импортирует сертификаты в Windows и отказывается перезаписывать непустую директорию; для нового набора можно передать другой `-OutputDirectory`.

В текущем workspace файлы уже созданы. Для установки доверенного корневого сертификата текущему пользователю Windows выполните [Import-Certificate](https://learn.microsoft.com/en-us/powershell/module/pki/import-certificate):

```powershell
Import-Certificate -FilePath 'C:\Users\webdew2\bancho\data\tls\bancho-local-ca.cer' -CertStoreLocation 'Cert:\CurrentUser\Root'
```

Также можно открыть `bancho-local-ca.cer` двойным щелчком, выбрать установку для текущего пользователя и хранилище «Доверенные корневые центры сертификации».

Для Go-сервера предназначены `data/tls/server.crt` и `data/tls/private/server.key`. Соответствующие поля конфигурации:

```json
{
  "tls_cert_file": "data/tls/server.crt",
  "tls_key_file": "data/tls/private/server.key"
}
```

Для обычного клиента также нужны порт 443, `public_url`, OAuth-параметры и маршруты из предыдущего раздела. Клиенту передаётся публичный `.cer`; приватные `.key` остаются на сервере. Весь каталог `data/` исключён из Git. На сгенерированных файлах проверены совпадение ключа, цепочка доверия и локальные HTTPS-соединения с каждым именем SAN без установки CA в Windows.

В текущем локальном `config.json` основной сертификат заменён на предоставленные `ce.crt` / `ce.key`. У `ce.crt` SAN содержит только `*.ppy.sh`: он подходит для `osu.ppy.sh` и `a.ppy.sh`, но не для `spectator.osu.ppy.sh`. Поэтому для spectator сохранена прежняя пара, которую Go выбирает по SNI:

```json
{
  "tls_cert_file": "ce.crt",
  "tls_key_file": "ce.key",
  "tls_additional_certificates": [
    {
      "cert_file": "data/tls/server.crt",
      "key_file": "data/tls/private/server.key"
    }
  ]
}
```

Для spectator по-прежнему нужен доверенный `data/tls/bancho-local-ca.cer` из команды установки выше. Сертификаты и ключи не изменяются; `*.crt` и `*.key` исключены из Git.

## Проверки и исходники протокола

```powershell
go test ./...
go vet ./...

# Необязательный read-only тест существующей базы:
$env:BANCHO_TEST_DSN = $env:BANCHO_DSN
go test ./lazer -run 'TestRipple.*Integration' -v -count=1
Remove-Item Env:\BANCHO_TEST_DSN
```

Тесты проверяют обычный пароль stable, ошибочные credentials, ограничения аккаунта, срок и ротацию токенов, отзыв сессии, восстановление данных после перезапуска, атомарность записи, привязку результата к аккаунту/карте/режиму, параллельную и повторную отправку, чат, права каналов, передачу кадров и SignalR framing. Внешний источник архивов проверяется на отсутствие переданных credentials.

Запросы и модели сверены с commit [`bb3e5591908d2525f544d7e8968f84f6f248ec1b`](https://github.com/ppy/osu/tree/bb3e5591908d2525f544d7e8968f84f6f248ec1b), в частности:

- [OAuth.cs](https://github.com/ppy/osu/blob/bb3e5591908d2525f544d7e8968f84f6f248ec1b/osu.Game/Online/API/OAuth.cs), [APIRequest.cs](https://github.com/ppy/osu/blob/bb3e5591908d2525f544d7e8968f84f6f248ec1b/osu.Game/Online/API/APIRequest.cs).
- [CreateSoloScoreRequest.cs](https://github.com/ppy/osu/blob/bb3e5591908d2525f544d7e8968f84f6f248ec1b/osu.Game/Online/Solo/CreateSoloScoreRequest.cs), [SubmitSoloScoreRequest.cs](https://github.com/ppy/osu/blob/bb3e5591908d2525f544d7e8968f84f6f248ec1b/osu.Game/Online/Solo/SubmitSoloScoreRequest.cs).
- [GetScoresRequest.cs](https://github.com/ppy/osu/blob/bb3e5591908d2525f544d7e8968f84f6f248ec1b/osu.Game/Online/API/Requests/GetScoresRequest.cs), [APIScoreWithPosition.cs](https://github.com/ppy/osu/blob/bb3e5591908d2525f544d7e8968f84f6f248ec1b/osu.Game/Online/API/Requests/Responses/APIScoreWithPosition.cs).
- [HubClientConnector.cs](https://github.com/ppy/osu/blob/bb3e5591908d2525f544d7e8968f84f6f248ec1b/osu.Game/Online/HubClientConnector.cs), [IMetadataServer.cs](https://github.com/ppy/osu/blob/bb3e5591908d2525f544d7e8968f84f6f248ec1b/osu.Game/Online/Metadata/IMetadataServer.cs), [ISpectatorServer.cs](https://github.com/ppy/osu/blob/bb3e5591908d2525f544d7e8968f84f6f248ec1b/osu.Game/Online/Spectator/ISpectatorServer.cs).
