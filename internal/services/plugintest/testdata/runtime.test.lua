local test = require("test")
local json = require("json")

local BASE = "https://api.acme.example"

local function run(t, command)
  local result = t:chat("runtime", { model = "command", messages = { { role = "user", content = command } } })
  return json.decode(result.choices[1].message.content)
end

local function ask(t)
  return t:chat("runtime", { model = "upstream", messages = { { role = "user", content = "hi" } } }).choices[1].message.content
end

test.case("storage keeps, updates, counts, pages and clears values", function(t)
  local result = run(t, "storage")
  t:equal(result.b, { n = 2 })
  t:equal(result.a, nil)
  t:equal(result.other, true)
  t:equal(result.count, 5)
  t:equal(result.page, 2)
  t:equal(result.more, true)
  t:equal(result.cleared, true)
end)

test.case("a stored value with a ttl ends", function(t)
  t:equal(run(t, "expiring").seen, nil)
  t:equal(run(t, "expiring").seen, "kept")
  t:advance("11s")
  t:equal(run(t, "expiring").seen, nil)
end)

test.case("the cache computes once until it is forgotten or ends", function(t)
  local first = run(t, "cache")
  t:equal({ first.first, first.second }, { 1, 1 })
  t:equal(first.failed, true, "a failed computation is not cached")
  t:equal(first.recovered, "value")
  t:equal(run(t, "cache").first, 1, "the value outlives the call")
  t:equal(run(t, "forget").first, 2)
  t:advance("61s")
  t:equal(run(t, "cache").first, 3)
end)

test.case("a lock frees itself when its body returns or raises", function(t)
  t:equal(run(t, "lock"), { held = "held", again = "free" })
end)

test.case("an expired token renews before the call", function(t)
  t:credentials { { id = "a", data = { access_token = "old", refresh_token = "r" }, expires_in = "-1m" } }
  t.http:on("POST", BASE .. "/token"):reply(200, { json = { access_token = "new" } })
  t.http:on("POST", BASE .. "/chat"):reply(200, { json = { text = "ok" } })

  t:equal(ask(t), "ok")

  t:equal(t.http.calls[1].url, BASE .. "/token")
  t:equal(t.http.calls[2].headers.authorization, "Bearer new")
  t:equal(t:credential("a").data.access_token, "new")
  t:equal(t:credential("a").data.refresh_token, "r")
end)

test.case("a 401 renews the token once and tries again", function(t)
  t:credentials { { id = "a", data = { access_token = "old", refresh_token = "r" } } }
  t.http:on("POST", BASE .. "/chat"):reply(401, { json = {} }):reply(200, { json = { text = "ok" } })
  t.http:on("POST", BASE .. "/token"):reply(200, { json = { access_token = "new" } })

  t:equal(ask(t), "ok")

  t:equal(t.http.calls[3].headers.authorization, "Bearer new")
end)

test.case("a refused renewal rejects the credential", function(t)
  t:switches { disable_failed_credentials = true }
  t:credentials { { id = "a", data = { access_token = "old", refresh_token = "r" }, expires_in = "-1m" } }
  t.http:on("POST", BASE .. "/token"):reply(401, { json = {} })

  t:raises("authentication_error", function() ask(t) end)

  t:equal(t:credential("a").disabled, true)
  t:contains(t:credential("a").disabled_reason, "the session ended")
end)

test.case("migrations convert each object once and disable what fails", function(t)
  t:settings { old_mode = "loud", old_token = "secret-value" }
  t:credentials {
    { id = "good", data = { token = "one" } },
    { id = "bad", data = { token = "broken" } },
    { id = "current", data = { access_token = "kept" } },
  }

  t:migrate("1.0.0")

  t:equal(t:credential("good").data, { access_token = "one" })
  t:equal(t:credential("current").data, { access_token = "kept" })
  t:equal(t:credential("bad").data, { token = "broken" })
  t:equal(t:credential("bad").disabled, true)
  t:contains(t:credential("bad").disabled_reason, "migration to 2.0.0 failed: ")
  t:contains(t:credential("bad").disabled_reason, "unreadable token")
  local settings = run(t, "settings")
  t:equal(settings.mode, "loud")
  t:equal(settings.old_mode, nil)
  t:equal(settings.token, "secret-value")
  t:equal(settings.old_token, nil)
  local log = run(t, "log")
  t:equal(log.storage_step, 2)
  t:equal(log.run_mode, "loud")
end)

test.case("a migration starts after the version it comes from", function(t)
  t:credentials { { id = "a", data = { token = "one" } } }

  t:migrate("2.0.0")

  t:equal(t:credential("a").data, { token = "one" })
  t:equal(run(t, "log").storage_step, 1)
end)

test.case("jobs and lifecycle hooks get their event", function(t)
  t:run_job("runtime", "count")
  local ok, message = pcall(function() t:run_job("runtime", "count", "tick") end)
  t:equal(ok, false)
  t:contains(tostring(message), "only by hand")
  t:lifecycle("runtime", "update", "1.9.0")
  t:lifecycle("runtime", "start", "enable")
  t:lifecycle("runtime", "stop", "disable")

  local log = run(t, "log")

  t:equal(log.install, 1)
  t:equal(log.job_count, 1)
  t:equal(log.updated_from, "1.9.0")
  t:equal(log.started, "enable")
  t:equal(log.stopped, "disable")
end)
