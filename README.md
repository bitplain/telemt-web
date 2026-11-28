# Telemt WEB для NX Panel

**Telemt WEB** добавляет в NX Panel интерфейс для управления Telegram WEB-прокси на уже работающем сервере Telemt. Откройте аддон кнопкой **Открыть** в NX, чтобы выдать WEB-ссылку с QR-кодом, проверить активные сеансы и расход трафика или отключить доступ. Аддон подключается к локальному Control API Telemt. Вход разрешён одному GitHub-аккаунту по его числовому ID.

**English summary.** Telemt WEB gives NX Panel administrators a web interface for an existing Telemt server. Open it from the NX addons list to issue or revoke Telegram WEB proxy links, generate QR codes, and check active sessions and traffic history.

## Установка с нуля в 0.4.0

Режим **«Установить новый Telemt»** подготовлен в ветке [`managed-telemt`](https://github.com/bitplain/telemt-web/tree/managed-telemt). Установщик сам скачивает Telemt, создаёт конфигурацию WEB и локального Control API, запускает службы, выпускает HTTPS-сертификаты через ACME и создаёт первый профиль. После регистрации его ссылку и QR-код можно открыть в аддоне.

В мастере задаются домены, порт админки и данные GitHub OAuth. Доменам нужны A-записи на выбранный сервер, а серверу — доступные TCP 80, 443 и порт админки. В [опубликованном релизе v0.3.0](https://github.com/bitplain/telemt-web/releases/tag/v0.3.0) доступно подключение готового Telemt.

**English summary.** The upcoming 0.4.0 release adds managed installation. It installs Telemt on a clean host, configures WEB and automatic HTTPS, and creates the first proxy profile.

## Что потребуется

- Linux amd64 или arm64 с systemd и Python 3.9+. Для самостоятельной загрузки с GitHub нужны curl и OpenSSL 3+ для проверки подписи релиза.
- Уже настроенный Telemt с WEB-vhost без `base_path`, публичным TCP 443 и Control API на loopback. Включите `secure = true` в `[general.modes]` для выдачи ссылок формата DD. Проверочная версия Telemt — 3.5.17.
- NX Panel 0.2.1 или новее.
- Отдельный HTTPS-адрес админки. Он используется также в GitHub OAuth. Укажите этот адрес в **Homepage URL**, а в **Authorization callback URL** добавьте `/auth/github/callback`. Например, `https://telemt-admin.example.com:8090/auth/github/callback`. Для **Allowed GitHub user ID** используйте поле `id` из `GET https://api.github.com/users/LOGIN`.

[Документация Telemt WEB](https://github.com/telemt/telemt/blob/3.5.17/docs/WEB/WEB_PROXY.en.md) · [Создание GitHub OAuth App](https://docs.github.com/en/apps/oauth-apps/building-oauth-apps/creating-an-oauth-app)

## Установка через NX

После публикации и проверки релиза откройте **Сервисы → Дополнения → Каталог → Telemt WEB → Установить**. Выберите **Как службу** и сервер, на котором работает Telemt. При необходимости выберите запуск по SSH.

| Поле мастера | Пример или значение |
| --- | --- |
| Сертификат HTTPS | `panel` для сертификата из NX. Выберите сертификат домена админки из хранилища панели |
| Порт аддона | Свободный TCP-порт от 1024 до 65535. По умолчанию `8090` |
| Публичный адрес админки | `https://telemt-admin.example.com:8090`. В режиме `panel` порт URL совпадает с выбранным портом |
| Домен Telegram WEB | `telegram-proxy.example.com`, имя существующего WEB-vhost |
| Адрес Telemt Control API | `http://127.0.0.1:9091` или ваш локальный адрес |
| Заголовок Authorization для Telemt | Полное значение заголовка из настройки Control API |
| GitHub Client ID и Client Secret | Данные вашего OAuth-приложения |
| ID разрешённого GitHub-аккаунта | Число из поля `id` |
| Часовой пояс истории трафика | Например, `UTC`. Выберите его до начала сбора истории |

В режиме `panel` укажите тот же HTTPS-адрес в поле **Адрес, по которому панель его достанет**. Хост аддона должен видеть адрес NX из мастера. Когда служба ответит, подтвердите регистрацию. Затем **Открыть** ведёт в админку, где действует вход через GitHub. Аддон получает сертификат NX при первом запуске по коду установки. При регистрации запрашивается право `certificates:read`, чтобы NX выдала токен для дальнейшего получения выбранного сертификата.

Если публичный порт занят, установщик сообщит об этом до замены службы. Укажите другой порт одновременно в мастере, публичном адресе и callback в GitHub. Порт Telegram WEB-прокси остаётся TCP 443.

Если опубликовать админку должен существующий обратный прокси, выберите `off`. Задайте локальный порт службы и направьте прокси на него. Поле «Публичный адрес админки» содержит HTTPS-адрес прокси. Тот же адрес можно использовать как адрес аддона для NX, если панель может к нему обратиться. Аддону нужны доступные через прокси пути `/.well-known/nx-addon.json`, `/health`, `/nx/setup` и `/nx/events`.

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
