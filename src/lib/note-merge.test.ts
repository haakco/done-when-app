import { describe, expect, it } from "vitest";
import fixtures from "../../fixtures/meeting-hud/note-merge/cases.json";
import { mergeNote, moveCaret } from "./note-merge";

describe("mergeNote", () => {
  it.each(fixtures.cases)("$name", ({ base, local, remote, expected }) => {
    expect(mergeNote(base, local, remote)).toBe(expected);
  });

  it("never repeats text while two devices keep typing and saving in turn", () => {
    const devices = [
      { base: "", body: "" },
      { base: "", body: "" },
    ];
    let saved = "";
    for (let round = 0; round < 8; round += 1) {
      devices.forEach((device, index) => {
        device.body += ` d${index}w${round}`;
      });
      for (const device of devices) {
        device.body = mergeNote(device.base, device.body, saved);
        saved = device.body;
        device.base = saved;
      }
    }
    const words = saved.trim().split(/\s+/);
    expect(words).toHaveLength(16);
    expect(new Set(words).size).toBe(16);
  });

  it("merges a very long note", () => {
    const base = Array.from({ length: 6000 }, (_, i) => `w${i}`).join(" ");
    expect(mergeNote(base, `${base} end`, `start ${base}`)).toBe(`start ${base} end`);
  });
});

describe("moveCaret", () => {
  it.each([
    ["text added after the caret", "one two", "one two three", 7, 7],
    ["text added before the caret", "one two", "zero one two", 7, 12],
    ["caret inside a word", "one two", "zero one two", 5, 10],
    ["caret at the start", "one", "zero one", 0, 0],
    ["own word replaced", "one two", "one three", 7, 9],
    ["after an emoji that was replaced", "b😀", "b😁", 3, 3],
    ["after a typed space that the other text also starts from", "one ", "one  two", 4, 4],
  ])("%s", (_name, before, after, caret, expected) => {
    expect(moveCaret(before, after, caret)).toBe(expected);
  });
});

it("loses nothing typed while two people type letter by letter and save at any moment", () => {
  for (let seed = 1; seed <= 2000; seed += 1) {
    let state = seed;
    const random = (below: number): number => {
      state = (state * 48_271) % 2_147_483_647;
      return state % below;
    };
    const people = ["a", "b"].map((who) => ({
      base: "",
      body: "",
      caret: 0,
      toType: ["one", "two", "three", "four"].map((word) => ` ${who}-${word}`).join(""),
    }));
    const typed = people.map(({ toType }) => toType).join("").replaceAll(" ", "");
    let saved = "";
    const sync = (person: (typeof people)[number], save: boolean): void => {
      const body = mergeNote(person.base, person.body, saved);
      person.caret = moveCaret(person.body, body, person.caret);
      person.body = body;
      person.base = saved;
      if (save) person.base = saved = body;
    };
    while (people.some(({ toType }) => toType !== "")) {
      const person = people[random(2)];
      if (!person) continue;
      const action = random(8);
      if (action < 2) sync(person, action === 0);
      else {
        person.body = person.body.slice(0, person.caret) + person.toType.slice(0, 1) + person.body.slice(person.caret);
        person.caret += person.toType === "" ? 0 : 1;
        person.toType = person.toType.slice(1);
      }
    }
    for (const person of [...people, ...people]) sync(person, true);
    let unmatched = saved;
    const lost = Array.from(typed).filter((letter) => {
      const found = unmatched.includes(letter);
      unmatched = unmatched.replace(letter, "");
      return !found;
    });
    expect(lost, `seed ${seed}: ${saved}`).toEqual([]);
  }
});
