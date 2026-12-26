import { describe, expect, it } from "vitest";
import { mergeRollCall } from "./roll-call-merge";

const base = { original: ["Alex", "Blair"], present: ["Alex", "Blair", "Gus"], additional: ["Gus"] };

describe("mergeRollCall", () => {
  it.each([
    [
      "keeps guests added on both devices and one device's absence",
      { original: ["Alex", "Blair"], present: ["Blair", "Gus", "Mine"], additional: ["Gus", "Mine"] },
      { original: ["Alex", "Blair"], present: ["Alex", "Blair", "Gus", "Theirs"], additional: ["Gus", "Theirs"] },
      { original: ["Alex", "Blair"], present: ["Blair", "Gus", "Theirs", "Mine"], additional: ["Gus", "Theirs", "Mine"] },
    ],
    [
      "does not bring back a removed guest",
      { original: ["Alex", "Blair"], present: ["Alex", "Blair"], additional: [] },
      base,
      { original: ["Alex", "Blair"], present: ["Alex", "Blair"], additional: [] },
    ],
  ])("%s", (_name, local, remote, expected) => {
    expect(mergeRollCall(base, local, remote)).toEqual(expected);
  });
});
