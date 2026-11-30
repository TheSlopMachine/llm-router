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
	"logs.followID":       "--follow и --id нельзя использовать вместе",
	"logs.limit":          "--limit должен быть не меньше 1",
	"logs.openEvents":     "открытие событий",
	"logs.queryEvents":    "запрос событий",

	"key.HOST":                  "адрес прослушивания",
	"key.PORT":                  "порт для дашборда, /api и /v1",
	"key.DB_PATH":               "основной файл базы данных",
	"key.CACHE_PATH":            "файл базы кэша, который можно пересоздать",
	"key.EVENTS_PATH":           "файл базы событий (логов)",
	"key.EVENTS_RETENTION_DAYS": "сколько дней хранить события",
	"key.LOG_LEVEL":             "debug, info, warn или error",
	"key.LUA_POOL_BUCKET_SIZE":  "свободных Lua-состояний на плагин, 0 отключает пул",
	"key.CREDENTIALS_KEY_FILE":  "файл ключа шифрования ключей провайдеров, создаётся при первом запуске",
	"key.CREDENTIALS_KEY":       "ключ шифрования ключей провайдеров в base64 вместо файла ключа",
	"key.ADMIN_PORT":            "порт loopback-слушателя администрирования без аутентификации; пусто отключает его",
	"key.DEV_UI_REDIRECT":       "адрес dev-фронтенда, на который перенаправляет дашборд",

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
