# Telemt WEB для NX Panel

**Telemt WEB** автоматически устанавливает Telegram WEB-прокси на чистый Linux-сервер или подключается к готовому Telemt. Откройте аддон кнопкой **Открыть** в NX, чтобы выдать WEB-ссылку с QR-кодом, посмотреть активные сеансы и расход трафика или отключить доступ. Вход разрешён одному GitHub-аккаунту по его числовому ID.

**English summary.** Telemt WEB can provision a new proxy or connect to an existing Telemt server. Managed mode installs Telemt, configures the WEB endpoint, obtains and renews HTTPS certificates through ACME, and creates a first profile. Open the addon from NX to copy the link or its QR code and manage sessions and traffic.

## Что потребуется

- Linux amd64 или arm64 с systemd и Python 3.9+. Для самостоятельной загрузки с GitHub нужны curl и OpenSSL 3+ для проверки подписи релиза.
- NX Panel 0.2.1 или новее.
- Отдельный HTTPS-адрес админки. Он используется также в GitHub OAuth. Укажите этот адрес в **Homepage URL**, а в **Authorization callback URL** добавьте `/auth/github/callback`. Например, `https://telemt-admin.example.com:8090/auth/github/callback`. Для **Allowed GitHub user ID** используйте поле `id` из `GET https://api.github.com/users/LOGIN`.

[Документация Telemt WEB](https://github.com/telemt/telemt/blob/3.5.17/docs/WEB/WEB_PROXY.en.md) · [Создание GitHub OAuth App](https://docs.github.com/en/apps/oauth-apps/building-oauth-apps/creating-an-oauth-app)

## Установка через NX

После публикации и проверки релиза откройте **Сервисы → Дополнения → Каталог → Telemt WEB → Установить**. Выберите **Как службу** и целевой сервер. При необходимости выберите запуск по SSH.

### Установить новый Telemt

Выберите чистый сервер Linux и режим Telemt `new`. Укажите домен админки и отдельный домен WEB-прокси. Их A-записи должны вести на выбранный сервер. Для автоматического HTTPS оставьте `acme-http` и примите условия издателя сертификатов. Серверу нужны входящие TCP 80 и 443, а также выбранный порт админки, по умолчанию TCP 8090. Если у WEB-домена несколько A-записей или сервер за NAT, укажите его точный публичный IPv4 в мастере.

Установщик скачает проверенную сборку Telemt 3.5.17, запустит её отдельной службой и создаст WEB-vhost, локальный Control API и первый профиль `nx-first-web`. Аддон сам получит и будет продлевать TLS-сертификаты для обоих доменов. После регистрации откройте аддон и нажмите **Ссылка и QR** напротив `nx-first-web`. Серверу нужен доступ к GitHub для скачивания Telemt и к ACME для выдачи сертификатов. Если в NX уже есть сертификат на оба домена, вместо ACME можно выбрать режим `panel`.

[Проверки ACME для выпуска сертификатов](https://letsencrypt.org/docs/challenge-types/)

### Подключить готовый Telemt

Выберите режим `existing`. Понадобится работающий WEB-vhost без `base_path`, публичный TCP 443 и Control API на loopback с `read_only = false`. Включите `secure = true` в `[general.modes]` для выдачи ссылок формата DD. Проверочная версия Telemt — 3.5.17.

| Поле мастера | Пример или значение |
| --- | --- |
| Сертификат HTTPS | `acme-http` для автоматического HTTPS нового Telemt. `panel` для сертификата из NX |
| Порт аддона | Свободный TCP-порт от 1024 до 65535. По умолчанию `8090` |
| Публичный адрес админки | `https://telemt-admin.example.com:8090`. В режиме `panel` порт URL совпадает с выбранным портом |
| Домен Telegram WEB | `telegram-proxy.example.com` |
| Адрес Telemt Control API | Для `existing` — `http://127.0.0.1:9091` или ваш локальный адрес |
| Заголовок Authorization для Telemt | Для `existing` — полное значение заголовка из настройки Control API |
| GitHub Client ID и Client Secret | Данные вашего OAuth-приложения |
| ID разрешённого GitHub-аккаунта | Число из поля `id` |
| Часовой пояс истории трафика | Например, `UTC`. Выберите его до начала сбора истории |

В режимах `acme-http` и `panel` укажите тот же HTTPS-адрес в поле **Адрес, по которому панель его достанет**. Хост аддона должен видеть адрес NX из мастера. Когда служба ответит, подтвердите регистрацию. Затем **Открыть** ведёт в админку, где действует вход через GitHub. Для режима `panel` аддон получает сертификат при первом запуске по коду установки и обновляет его через токен с правом `certificates:read`.

Если публичный порт занят, установщик сообщит об этом до замены службы. Укажите другой порт одновременно в мастере, публичном адресе и callback в GitHub. Порт Telegram WEB-прокси остаётся TCP 443.

Если в режиме `existing` админку обслуживает обратный прокси, выберите `off`. Задайте локальный порт службы и направьте прокси на него. Поле «Публичный адрес админки» содержит HTTPS-адрес прокси. Тот же адрес можно использовать как адрес аддона для NX, если панель может к нему обратиться. Аддону нужны доступные через прокси пути `/.well-known/nx-addon.json`, `/health`, `/nx/setup` и `/nx/events`.

[Установка из NX](https://docs.nx-panel.org/start/install-addon) · [Сертификаты аддонов NX](https://docs.nx-panel.org/addons/directory#https-for-the-addon)

## Ручная установка из этого комплекта

Используйте `off` с уже настроенным HTTPS-прокси. Скопируйте шаблон и заполните своими значениями. Поле `github_oauth.allowedUserId` задаётся числом. Секреты остаются на сервере в файлах, доступных root.

```sh
sha256sum -c SHA256SUMS
sudo install -d -m 0700 /etc/nx-addon-telemt-web
sudo install -m 0600 config.example.json /etc/nx-addon-telemt-web/config.json
sudoedit /etc/nx-addon-telemt-web/config.json
sudo sh ./install.sh --method script
```

При первой ручной установке без поля `port` установщик использует свободный `8090` или выбирает доступный локальный порт. Адрес выводится после установки и сохраняется для обновлений. Направьте существующий HTTPS-прокси на выведенный адрес. Пример внутри настроенного HTTPS-сервера Nginx для порта 8090.

```nginx
location / {
    access_log off;
    proxy_pass http://127.0.0.1:8090;
    proxy_set_header Host $http_host;
    proxy_set_header X-Real-IP $remote_addr;
    proxy_set_header X-Forwarded-For $remote_addr;
    proxy_set_header X-Forwarded-Proto https;
}
```

Зарегистрируйте собственный аддон в **Сервисы → Дополнения** и укажите его HTTPS-адрес, путь здоровья `/health` и вход `/`. Аддон управляет Telemt через локальный API, поэтому ему не нужны права управления пользователями и узлами NX.

Для применения изменённой ручной конфигурации передайте установщику `--config /etc/nx-addon-telemt-web/config.json`. Для отдельного бинарного архива передайте `--binary-file FILE --sha256 HASH` с доверенной контрольной суммой. Установка из комплекта повторно использует сохранённые настройки. После обновления мастер NX сохраняет историю и регистрацию. Установщик проверяет здоровье службы и возвращает предыдущий релиз при ошибке.

Установщик, скачанный отдельно, получает последний релиз на GitHub. Перед запуском он сверяет подпись `SHA256SUMS` с публичным ключом Bitplain и проверяет SHA-256 архива. Чтобы указать конкретный релиз, добавьте `--version v0.3.0`.

История и файлы регистрации находятся в `/var/lib/nx-addon-telemt-web`. Команда `sudo sh ./install.sh --uninstall` останавливает и снимает службу, сохраняя настройки и историю. Диагностика доступна через `sudo journalctl -u nx-addon-telemt-web.service`.

## Сборка и публикация

Нужны Go версии из `go.mod`, Python 3 и tar.

```sh
go test ./...
go vet ./...
go run github.com/nx-panel/addon-kit/cmd/nx-addon check nx-addon.json
./build-release.sh
```

Подпишите манифест до сборки, затем подпишите `SHA256SUMS` тем же ключом. Установщик в архиве релиза должен совпадать с `install.sh` в Git-теге. Сборщик копирует его без изменений. Передайте ссылку на репозиторий, контакт и публичный ключ через форму NX. Закрытый ключ подписи и конфигурации пользователей остаются вне репозитория.

[Требования NX к релизу](https://docs.nx-panel.org/addons/manifest#signing) · [Форма подачи в каталог](https://addons.nexora-panel.org/submit?lang=ru)

## Лицензия

Telemt WEB © 2026 Bitplain. Исходный код распространяется по [лицензии MIT](LICENSE). Тексты лицензий зависимостей приведены в [THIRD_PARTY_NOTICES.txt](THIRD_PARTY_NOTICES.txt).
