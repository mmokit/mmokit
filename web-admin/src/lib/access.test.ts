import { describe, it, expect } from "vitest";
import { PAGE_REQUIREMENTS, permits, requiredGrant } from "./access";

const none = () => false;

describe("page access", () => {
  it("refuses every page before a session exists", () => {
    expect(permits(PAGE_REQUIREMENTS["/settings"], null, none)).toBe(false);
  });

  it("opens a page whose area, topic or verb the session holds", () => {
    const s = { reads: ["audit"], topics: ["cells"] };
    expect(permits(PAGE_REQUIREMENTS["/audit"], s, none)).toBe(true);
    expect(permits(PAGE_REQUIREMENTS["/cluster"], s, none)).toBe(true);
    expect(permits(PAGE_REQUIREMENTS["/players"], s, none)).toBe(false);
    expect(permits(PAGE_REQUIREMENTS["/users"], s, none)).toBe(false);
    expect(permits(PAGE_REQUIREMENTS["/users"], s, (v) => v === "admin.operator.list")).toBe(true);
    expect(permits(PAGE_REQUIREMENTS["/settings"], s, none)).toBe(true);
  });

  it("names the missing grant", () => {
    expect(requiredGrant(PAGE_REQUIREMENTS["/audit"])).toBe("admin.read.audit");
    expect(requiredGrant(PAGE_REQUIREMENTS["/cluster"])).toBe("admin.stream.cells");
  });
});
