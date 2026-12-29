package i18n

var russian = map[string]string{
	"root.short": "llm-router - минималистичный шлюз маршрутизации LLM",

	"serve.initFailed":     "инициализация сервера",
	"serve.passwordNotSet": "пароль дашборда не задан; выполни: llm-router passwd",

	"status.label.dashboard": "дашборд",
	"status.value.answering": "отвечает",
	"status.value.silent":    "не отвечает",

	"logs.short": "Показать события сервера",
	"logs.long": `Показывает события, которые сохранил сервер. Команда читает базу событий
напрямую, поэтому сервер может не работать, и запускается из любого
терминала.

--severity задаёт минимальный уровень: debug, info, warn, error или fatal.
Сервер сохраняет только события не ниже своего LLM_ROUTER_LOG_LEVEL, поэтому
"--severity debug" не покажет то, что ниже этого уровня.

--subsystem оставляет одну часть сервера, например providers,
virtual_models, plugins, plugin_repos, tokens, credentials, proxy или
docker. --filter и --exclude точно сравнивают любой другой ключ
события: "--filter code=rate_limit" сравнивает значение, "--filter token_id"
находит события, где есть этот ключ. Оба флага можно повторять. Список
ключей в docs/EVENT-KEYS.md.

--from и --to принимают время RFC 3339 или возраст: 30m, 6h, 2d.`,
	"logs.flag.subsystem": "только события этой подсистемы",
	"logs.flag.severity":  "минимальный уровень: debug, info, warn, error, fatal",
	"logs.flag.filter":    "только события с ключом key[=value]; можно повторять",
	"logs.flag.exclude":   "пропустить события с ключом key[=value]; можно повторять",
	"logs.flag.id":        "показать одно событие по id",
	"logs.flag.from":      "только события с момента RFC 3339 или возраста (30m, 6h, 2d)",
	"logs.flag.to":        "только события до момента RFC 3339 или возраста",
	"logs.flag.limit":     "сколько последних событий показать",
	"logs.flag.follow":    "ждать новые события",
	"logs.flag.json":      "один JSON-объект на строку",
	"logs.reading":        "читаю %s",
	"logs.noDatabase":     "нет базы событий в %s: сервер ещё не запускался",

	"plugin.short": "Управление плагинами",
	"plugin.long": `Управление плагинами. install, list, remove и dev обращаются к
запущенному роутеру через его локальный административный порт
(LLM_ROUTER_ADMIN_PORT). check, test, stubs и index работают без роутера.`,
	"plugin.check.short": "Проверить файлы плагинов без роутера",
	"plugin.check.long": `Выполнить пробную установку каждого файла плагина без роутера: манифест,
объявления и библиотеки, которые он фиксирует. Библиотеки берутся из каталога
плагина, из llm-router-libraries/ рядом с ним и из репозиториев, которые
роутер уже загрузил.`,
	"plugin.check.pass":   "ok   %s: %s %s",
	"plugin.check.fail":   "FAIL %s: %s",
	"plugin.check.failed": "плагинов не прошло проверку: %d",
	"plugin.test.short":   "Запустить тесты файлов плагинов",
	"plugin.test.long": `Запустить <имя>.test.lua рядом с каждым файлом плагина, без сети: каждый
случай получает чистую базу, HTTP уходит в заглушки теста, время заморожено.
Библиотеки берутся из каталога плагина и из llm-router-libraries/ рядом с ним.
Для каталога проверяются все плагины с файлом тестов.`,
	"plugin.test.none":    "у %s нет файла тестов",
	"plugin.test.noCases": "%s: нет случаев для запуска",
	"plugin.test.pass":    "ok   %s: %s (%s)",
	"plugin.test.fail":    "FAIL %s: %s (%s)",
	"plugin.test.summary": "прошло %d, упало %d, плагинов без тестов %d",
	"plugin.test.failed":  "упало случаев: %d",
	"plugin.flag.run":     "запускать только случаи, в названии которых есть этот текст",
	"plugin.stubs.short":  "Записать описания типов API плагинов для LuaLS",
	"plugin.stubs.long": `Записать в каталог по одному файлу описаний на модуль и types.lua.
Добавьте каталог в workspace.library языкового сервера Lua, и редактор
будет дополнять и проверять код плагинов. Повторите после обновления роутера.`,
	"plugin.stubs.written": "Записано файлов: %d, каталог %s",
	"plugin.index.short":   "Записать index.json репозитория плагинов",
	"plugin.index.long": `Записать llm-router-plugins/index.json рабочей копии репозитория по
плагинам из llm-router-plugins/ и библиотекам из llm-router-libraries/.
У каждого файла должен быть верный манифест, а каждый диапазон библиотеки
в плагине должен совпадать с библиотекой из репозитория. Плагины текущего
индекса сохраняют свой порядок.`,
	"plugin.index.title":      "у индекса нет названия: передайте --title",
	"plugin.index.written":    "записан %s",
	"plugin.flag.title":       "название репозитория (по умолчанию текущее)",
	"plugin.flag.description": "описание репозитория (по умолчанию текущее)",
	"plugin.install.short":    "Установить файлы плагинов или все плагины каталога",
	"plugin.install.long": `Установить файлы плагинов. Для каталога ставятся все файлы .lua, кроме
тестов. Плагин с тем же id заменяется на месте и сохраняет хранилище,
провайдеров и учётные данные. Файл, чей id и версия уже установлены,
пропускается.

Перед каждой установкой команда показывает хосты, образы Docker и
библиотеки и просит подтверждения. --yes подтверждает без вопроса. Версия
старше установленной требует --force.`,
	"plugin.remove.short": "Удалить установленный плагин",
	"plugin.remove.long": `Удалить плагин вместе с его провайдерами, учётными данными, хранилищем и
контейнерами. Перед удалением команда просит подтверждения.`,
	"plugin.remove.effect":  "%s %s: будут удалены провайдеры (%s), их учётные данные, хранилище и контейнеры",
	"plugin.remove.confirm": "Удалить? [y/N] ",
	"plugin.removed":        "%s удалён",
	"plugin.notInstalled":   "плагин %s не установлен",
	"plugin.dev.short":      "Переустанавливать плагин при каждом сохранении",
	"plugin.dev.long": `Установить файл плагина, переустанавливать его при каждом сохранении файла
или его локальных библиотек и показывать журнал плагина. Если проверка не
проходит, роутер оставляет последнюю рабочую версию. Подтверждение нужно в
первый раз и когда меняются разрешения.`,
	"plugin.dev.watching":       "слежу за %s, Ctrl+C завершает работу",
	"plugin.dev.failed":         "FAIL %s: %s",
	"plugin.dev.directory":      "%s это каталог: укажите один файл плагина",
	"plugin.list.short":         "Показать установленные плагины",
	"plugin.flag.yes":           "подтвердить разрешения без вопроса",
	"plugin.flag.force":         "разрешить установку более старой версии",
	"plugin.flag.json":          "один JSON-объект на строку",
	"plugin.noAdmin":            "административный порт выключен: задайте LLM_ROUTER_ADMIN_PORT и перезапустите роутер",
	"plugin.notRunning":         "роутер не отвечает на %s: сначала запустите его",
	"plugin.emptyDirectory":     "в %s нет файлов плагинов",
	"plugin.current":            "%s %s уже актуален",
	"plugin.installed":          "%s %s установлен",
	"plugin.skipped":            "%s пропущен",
	"plugin.summary":            "установлено %d, уже актуальны %d",
	"plugin.downgrade":          "%s: установленная %s новее %s; передайте --force, чтобы поставить старую версию",
	"plugin.needsYes":           "нет терминала для подтверждения: передайте --yes",
	"plugin.confirm":            "Установить? [y/N] ",
	"plugin.approval":           "%s %s (API плагинов %s)",
	"plugin.hosts":              "хосты: %s",
	"plugin.unsafe":             "небезопасный: доступ к любым публичным внешним хостам (localhost, локальная сеть и приватные адреса заблокированы)",
	"plugin.docker":             "образы Docker: %s",
	"plugin.libraries":          "библиотеки: %s",
	"plugin.widens":             "эта версия просит больше, чем установленная",
	"plugin.state.active":       "активен",
	"plugin.state.disabled":     "выключен",
	"plugin.state.incompatible": "несовместим",
	"logs.followID":             "--follow и --id нельзя использовать вместе",
	"logs.limit":                "--limit должен быть не меньше 1",
	"logs.openEvents":           "открытие событий",
	"logs.queryEvents":          "запрос событий",

	"key.HOST":                         "адрес прослушивания",
	"key.PORT":                         "порт для дашборда, /api и /v1",
	"key.DB_PATH":                      "основной файл базы данных",
	"key.CACHE_PATH":                   "файл базы кэша, который можно пересоздать",
	"key.EVENTS_PATH":                  "файл базы событий (логов)",
	"key.EVENTS_RETENTION_DAYS":        "сколько дней хранить события",
	"key.METRICS_RETENTION":            "сколько дней хранить дневную статистику, например 730d",
	"key.LOG_LEVEL":                    "debug, info, warn или error",
	"key.LUA_POOL_BUCKET_SIZE":         "свободных Lua-состояний на плагин, 0 отключает пул",
	"key.LUA_STATE_MEMORY_LIMIT":       "предел памяти одного Lua-состояния",
	"key.LUA_STATE_RETAINED_LIMIT":     "сколько памяти Lua-состояние держит между вызовами",
	"key.LUA_PLUGIN_IDLE_MEMORY_LIMIT": "сколько памяти держат свободные Lua-состояния одного плагина",
	"key.LUA_STATE_IDLE_TIMEOUT":       "свободные Lua-состояния закрываются после такого простоя",
	"key.CREDENTIALS_KEY_FILE":         "файл ключа шифрования ключей провайдеров, создаётся при первом запуске",
	"key.CREDENTIALS_KEY":              "ключ шифрования ключей провайдеров в base64 вместо файла ключа",
	"key.ADMIN_PORT":                   "порт loopback-слушателя администрирования без аутентификации; пусто отключает его",
	"key.DEV_UI_REDIRECT":              "адрес dev-фронтенда, на который перенаправляет дашборд",

	"password.short": "Задать пароль дашборда",
	"password.long": `Задаёт пароль дашборда. Без него сервер не запускается.

Без флага-источника команда дважды спрашивает пароль в терминале.
Изменение действует сразу, перезапуск не нужен.

--if-absent не трогает уже заданный пароль. Используй его в entrypoint
контейнера: пароль из секрета — только первое значение, поэтому пароль,
изменённый в дашборде, переживает перезапуски. Пароль в --password виден
в списке процессов и истории shell; лучше --password-stdin.`,
	"password.flag.stdin":     "прочитать пароль из stdin",
	"password.flag.value":     "пароль аргументом (виден в ps и истории shell)",
	"password.flag.generate":  "сгенерировать случайный пароль и вывести его в stdout",
	"password.flag.ifAbsent":  "ничего не делать, если пароль уже задан",
	"password.empty":          "--password не должен быть пустым",
	"password.check":          "проверка пароля дашборда",
	"password.alreadySet":     "пароль дашборда уже задан",
	"password.setFailed":      "установка пароля дашборда",
	"password.created":        "пароль дашборда задан",
	"password.updated":        "пароль дашборда обновлён",
	"password.warnArgument":   "внимание: пароль в командной строке виден в списке процессов и истории shell",
	"password.noSource":       "нет источника пароля: используй --password-stdin или --generate, либо запусти в терминале",
	"password.prompt.new":     "Новый пароль: ",
	"password.prompt.repeat":  "Повтори пароль: ",
	"password.mustNotBeEmpty": "пароль не должен быть пустым",
	"password.mismatch":       "пароли не совпадают",
	"password.tooLong":        "пароль длиннее %d байт",
	"prompt.readPassword":     "чтение пароля",
	"cli.generatePassword":    "генерация пароля",
	"cli.severity":            "неверный уровень %q: нужен debug, info, warn, error или fatal",
	"cli.time":                "неверное время %q: нужен RFC 3339 (2026-10-21T09:00:00Z) или возраст вроде 30m, 6h, 2d",
	"cli.filter":              "неверный фильтр %q: нужен key или key=value",

	"update.backup": "копирование %s",
	"update.copy":   "копия базы: %s",
}
