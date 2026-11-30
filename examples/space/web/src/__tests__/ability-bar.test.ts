import { describe, test, expect } from "bun:test";
import { isSkillshotMode, TargetingMode } from "../ui/ability-bar";

// Every TargetingMode must be classified by isSkillshotMode, which drives the
// aim-confirm UX in input.ts. A mode added to the enum without a case throws
// here; TestClientTargetingModesMatchServer (Go) keeps the enum in step with
// the server's item.TargetingMode.
describe("isSkillshotMode", () => {
  // The classification decided for each mode. A new mode must be added here
  // too, which forces the decision rather than defaulting it.
  const expected: Record<string, boolean> = {
    Self: false,
    LockOn: false,
    SkillshotLine: true,
    SkillshotGround: true,
    SkillshotChannel: true,
    CursorPick: true,
  };

  const members = Object.entries(TargetingMode).filter(
    (entry): entry is [string, TargetingMode] => typeof entry[1] === "number",
  );

  test("enumerates the runtime enum", () => {
    expect(members.length).toBeGreaterThan(0);
    expect(members.map(([name]) => name).sort()).toEqual(Object.keys(expected).sort());
  });

  for (const [name, mode] of members) {
    test(`classifies ${name}`, () => {
      expect(isSkillshotMode(mode)).toBe(expected[name]);
    });
  }
});
