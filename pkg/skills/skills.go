// Package skills builds skill policies for a3 requests.
//
// Each helper constructs the a3.SkillPolicy for one SkillMode, so callers
// rarely need to spell the struct out by hand:
//
//	a3.Request{Skills: skills.Allow("review")} // only the named skills
//	a3.Request{Skills: skills.Deny("deploy")}  // every skill except these
//	a3.Request{Skills: skills.None()}          // an empty skill registry
//	a3.Request{Skills: skills.Default()}       // provider default behavior
//
// Leaving Request.Skills unset is equivalent to Default.
package skills

import "github.com/grafana/a3"

// Allow returns a policy that keeps only the named skills available.
func Allow(names ...string) a3.SkillPolicy {
	return a3.SkillPolicy{Mode: a3.SkillModeOnly, Skills: names}
}

// Deny returns a policy that keeps every native skill except the named ones.
func Deny(names ...string) a3.SkillPolicy {
	return a3.SkillPolicy{Mode: a3.SkillModeExcept, Skills: names}
}

// None returns a policy that requests an empty native skill registry.
func None() a3.SkillPolicy {
	return a3.SkillPolicy{Mode: a3.SkillModeNone}
}

// Default returns the zero policy, which preserves the provider's default
// skill behavior.
func Default() a3.SkillPolicy {
	return a3.SkillPolicy{}
}
