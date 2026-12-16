-- One key, one server clock, one write including expiry. State records the
-- remaining tokens and the last refill tick, never a client's wall clock.
-- Lua numbers are doubles; keep both counts and timestamps in base 10^9.
local B = 1000000000
local function normalize(hi, lo)
    return hi + math.floor(lo / B), lo % B
end

local function less(a, b, c, d)
    return a < c or (a == c and b < d)
end

-- Return both the whole refill count and the phase remainder. Below 9e15
-- nanoseconds the dividend and divisor are exact integers in a double.
-- For extremely long gaps use binary long division (at most 64 steps).
local function ticks(s, ns, stepS, stepNS)
    if less(s, ns, stepS, stepNS) then return 0, 0, s, ns end
    if s < 9000000 then
        local elapsed, step = s * B + ns, stepS * B + stepNS
        local hi, lo = normalize(0, math.floor(elapsed / step))
        return hi, lo, normalize(0, elapsed % step)
    end
    local hi, lo, rs, rn = ticks(s, ns, normalize(stepS * 2, stepNS * 2))
    local bit = 0
    if not less(rs, rn, stepS, stepNS) then
        rs, rn = normalize(rs - stepS, rn - stepNS)
        bit = 1
    end
    hi, lo = normalize(hi * 2, lo * 2 + bit)
    return hi, lo, rs, rn
end

local now = redis.call('TIME')
local sec, ns = tonumber(now[1]), tonumber(now[2]) * 1000
local maxHi, maxLo = tonumber(ARGV[1]), tonumber(ARGV[2])
local hi, lo, fillS, fillNS = maxHi, maxLo, sec, ns
local oldExpiry = 0
local state = redis.call('GET', KEYS[1])
if state then
    local a, b, c, d, e = string.match(state, '^(%d+):(%d+):(%d+):(%d+):(%d+)$')
    if not a or #a > 10 or #b > 9 or #c > 11 or #d > 9 or #e > 15 then
        return redis.error_reply('ERR invalid rate limit state')
    end
    hi, lo, fillS, fillNS, oldExpiry = tonumber(a), tonumber(b), tonumber(c), tonumber(d), tonumber(e)
    -- A clock correction never moves the refill origin backwards.
    if not less(sec, ns, fillS, fillNS) then
        local ds, dn = normalize(sec - fillS, ns - fillNS)
        local addHi, addLo, rs, rn = ticks(ds, dn, tonumber(ARGV[3]), tonumber(ARGV[4]))
        hi, lo = normalize(hi + addHi, lo + addLo)
        fillS, fillNS = normalize(sec - rs, ns - rn)
    end
    if less(maxHi, maxLo, hi, lo) then hi, lo = maxHi, maxLo end
end

-- An empty bucket normally needs no write. A longer policy during a
-- rolling deployment must still extend the old expiry on a denial.
local retention = tonumber(ARGV[5])
local horizon = fillS * 1000 + math.ceil(fillNS / 1000000) + retention
local allowed = 1
if hi == 0 and lo == 0 then
    if oldExpiry >= horizon then return 0 end
    allowed = 0
else
    hi, lo = normalize(hi, lo - 1)
end
local expiry = math.max(oldExpiry, horizon, sec * 1000 + math.ceil(ns / 1000000) + retention)
local value = string.format('%.0f:%.0f:%.0f:%.0f:%.0f', hi, lo, fillS, fillNS, expiry)
redis.call('SET', KEYS[1], value, 'PXAT', string.format('%.0f', expiry))
return allowed
