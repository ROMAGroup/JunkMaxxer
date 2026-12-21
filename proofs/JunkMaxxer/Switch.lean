/-
The two switches. Go: internal/rules.AgentMayRun, used by internal/control and internal/daemon.
-/
namespace JunkMaxxer.Switch

def agentMayRun (master agent : Bool) : Bool := master && agent

/-- With JunkMaxxer switched off the agent does not run, whatever its own switch says. -/
theorem master_off (agent : Bool) : agentMayRun false agent = false := by
  cases agent <;> rfl

/-- With its own switch off the agent does not run, whatever the master switch says. -/
theorem agent_off (master : Bool) : agentMayRun master false = false := by
  cases master <;> rfl

/-- The agent runs exactly when both switches are on. -/
theorem needs_both (master agent : Bool) :
    agentMayRun master agent = true ↔ master = true ∧ agent = true := by
  cases master <;> cases agent <;> decide

end JunkMaxxer.Switch
