-- PipeFire routing rules hook for WirePlumber 0.5.
--
-- Installed and owned by PipeFire (`pipefire rule …`); it is rewritten on every
-- rule change, so edit the rules, not this file.
--
-- Rules live in the `pipefire.rules` section, one wireplumber.conf.d fragment
-- per rule, in the stock matches/actions format:
--
--   pipefire.rules = [
--     { matches = [ { application.name = "~firefox.*" } ]
--       actions = { pipefire-route = { rule = "web", target = "my-sink" } } }
--   ]
--
-- The hook runs on `select-target` after linking/find-defined-target, so an
-- explicit target (an app's own target.object, or a stream moved by hand in a
-- mixer) still wins. The first matching rule whose target exists and can be
-- linked decides; otherwise the stock hooks pick the target as usual.

lutils = require ("linking-utils")
cutils = require ("common-utils")
log = Log.open_topic ("s-linking")

local rules = Conf.get_section_as_json ("pipefire.rules", Json.Array {})

-- Every rule (in file order) whose matches fit props, as { rule, target }.
local function candidates (props)
  local out = {}
  JsonUtils.match_rules (rules, props, function (action, value)
    if action == "pipefire-route" then
      local v = value:parse ()
      if type (v) == "table" and type (v.target) == "string" then
        table.insert (out, { rule = tostring (v.rule), target = v.target })
      end
    end
    return true
  end)
  return out
end

local function find_linkable (om, si_props, name)
  local direction = cutils.getTargetDirection (si_props)
  for lnkbl in om:iterate { type = "SiLinkable" } do
    local tp = lnkbl.properties
    if tp ["node.name"] == name and tp ["item.node.direction"] == direction and
        lutils.canLink (si_props, lnkbl) then
      return lnkbl
    end
  end
  return nil
end

SimpleEventHook {
  name = "linking/pipefire-route",
  after = "linking/find-defined-target",
  before = { "linking/find-filter-target", "linking/find-default-target",
             "linking/find-best-target", "linking/prepare-link" },
  interests = {
    EventInterest {
      Constraint { "event.type", "=", "select-target" },
    },
  },
  execute = function (event)
    local source, om, si, si_props, si_flags, target =
        lutils:unwrap_select_target_event (event)

    -- an earlier hook already decided
    if target then
      return
    end

    -- only streams; device nodes are linked by other policy
    local mclass = si_props ["media.class"] or ""
    if not mclass:find ("^Stream/") then
      return
    end

    -- match against the full node properties (application.*, media.*)
    local props = si_props
    local node = si:get_associated_proxy ("node")
    if node and node.properties then
      props = node.properties
    end

    for _, c in ipairs (candidates (props)) do
      local t = find_linkable (om, si_props, c.target)
      if t then
        local ok, can_passthrough = lutils.checkPassthroughCompatibility (si, t)
        if ok then
          log:info (si, string.format ("pipefire rule %s: %s -> %s",
              c.rule, tostring (props ["node.name"]), c.target))
          si_flags.has_defined_target = true
          si_flags.has_node_defined_target = false
          si_flags.can_passthrough = can_passthrough
          event:set_data ("target", t)
          return
        end
      else
        log:debug (si, string.format ("pipefire rule %s: target %s not available",
            c.rule, c.target))
      end
    end
  end
}:register ()
