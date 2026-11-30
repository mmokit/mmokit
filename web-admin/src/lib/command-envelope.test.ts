import { describe, it, expect, beforeEach, vi } from "vitest";
import { rowsFromResp, type TuneRow } from "./tunables";
import { listEntities } from "./entities";

// RouteAllHosts verbs answered by more than one host return `targets[]`, whose
// elements are raw cmdsys.TargetResult values (pkg/cmdsys/command.go). That
// struct has no JSON tags, so its keys arrive capitalized: TargetID, OK,
// Result, Error. A reader that expects `result`/`ok` sees nothing.
function tuneRow(system: string, field: string, value: string): TuneRow {
  return { System: system, Field: field, Value: value, Default: "0", Min: "", Max: "", Kind: "int" };
}

describe("all-host command envelope", () => {
  beforeEach(() => {
    vi.restoreAllMocks();
  });

  it("tunables merge capitalized targets[] across hosts", () => {
    // The wire shape, not the reader's narrower type: built as unknown.
    const resp: unknown = {
      ok: true,
      targets: [
        { TargetID: "host-a", OK: true, Result: { Rows: [tuneRow("Ability", "Range", "1")] }, Error: "" },
        {
          TargetID: "host-b",
          OK: true,
          Result: { Rows: [tuneRow("Ability", "Range", "1"), tuneRow("Network", "Rate", "2")] },
          Error: "",
        },
      ],
    };
    const rows = rowsFromResp(resp as Parameters<typeof rowsFromResp>[0]);
    expect(rows.map((r) => `${r.System}.${r.Field}`)).toEqual(["Ability.Range", "Network.Rate"]);
  });

  it("entity list merges capitalized targets[] across hosts", async () => {
    const entity = (netID: number, host: string) => ({
      NetID: netID, Kind: "ship", WorldX: 0, WorldY: 0, CellID: "cell_0_0", HostID: host,
    });
    vi.stubGlobal(
      "fetch",
      vi.fn(async () =>
        new Response(
          JSON.stringify({
            ok: true,
            traceId: "t1",
            targets: [
              { TargetID: "host-a", OK: true, Result: { Entities: [entity(1, "host-a")] }, Error: "" },
              { TargetID: "host-b", OK: true, Result: { Entities: [entity(1, "host-b"), entity(2, "host-b")] }, Error: "" },
            ],
          }),
          { status: 200, headers: { "content-type": "application/json" } },
        ),
      ),
    );
    const rows = await listEntities();
    expect(rows.map((r) => r.NetID)).toEqual([1, 2]);
  });
});
