-- Atomic token-bucket + daily cost ceiling check.
-- KEYS[1] = rate-limit hash key ("rl:" .. tenant)
-- KEYS[2] = daily budget key ("budget:" .. tenant .. ":" .. date)
-- ARGV[1] = burst capacity (tokens)
-- ARGV[2] = refill rate (tokens per second)
-- ARGV[3] = requested tokens (cost >= 1)
-- ARGV[4] = daily cost cap in microdollars (0 = unlimited)
-- ARGV[5] = estimated cost in microdollars
-- ARGV[6] = TTL seconds for keys

local t = redis.call('TIME')
local now_ms = tonumber(t[1]) * 1000 + math.floor(tonumber(t[2]) / 1000)

local cap = tonumber(ARGV[1])
local rate_per_ms = tonumber(ARGV[2]) / 1000.0
local req_tokens = tonumber(ARGV[3])
local daily_cap = tonumber(ARGV[4])
local est_cost = tonumber(ARGV[5])
local ttl_sec = tonumber(ARGV[6])

if daily_cap > 0 then
  local spent = tonumber(redis.call('GET', KEYS[2]) or '0')
  if spent + est_cost > daily_cap then
    return {0, 0, 60000, 'daily_budget_exceeded'}
  end
end

local vals = redis.call('HMGET', KEYS[1], 'tokens', 'ts')
local tokens = tonumber(vals[1])
local last_ts = tonumber(vals[2])

if tokens == nil or last_ts == nil then
  tokens = cap
  last_ts = now_ms
else
  local elapsed = math.max(0, now_ms - last_ts)
  tokens = math.min(cap, tokens + elapsed * rate_per_ms)
end

if tokens < req_tokens then
  local deficit = req_tokens - tokens
  local retry_ms = math.ceil(deficit / math.max(rate_per_ms, 0.0001))
  redis.call('HSET', KEYS[1], 'tokens', tokens, 'ts', now_ms)
  redis.call('EXPIRE', KEYS[1], ttl_sec)
  return {0, math.floor(tokens), retry_ms, 'rate_limited'}
end

tokens = tokens - req_tokens
redis.call('HSET', KEYS[1], 'tokens', tokens, 'ts', now_ms)
redis.call('EXPIRE', KEYS[1], ttl_sec)

if daily_cap > 0 and est_cost > 0 then
  redis.call('INCRBY', KEYS[2], est_cost)
  redis.call('EXPIRE', KEYS[2], 172800)
end

return {1, math.floor(tokens), 0, 'ok'}
