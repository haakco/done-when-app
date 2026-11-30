import type { CurrentAppProfile, CurrentAppProfileField } from "@haakco/custd-sdk";
import { describe, expect, it } from "vitest";
import { profileIdentity } from "./profile";

function field(fieldKey: string, value: string | undefined, present = value !== undefined): CurrentAppProfileField {
  return { fieldKey, present, initialized: present, required: false, editableBy: "user", editable: true, ...(value === undefined ? {} : { value }) };
}

const profile = (...fields: CurrentAppProfileField[]): CurrentAppProfile => ({ fields });

describe("profile identity", () => {
  it("prefers the display name, then given and family name, then nothing", () => {
    expect(profileIdentity(profile(field("display_name", " Sam "), field("given_name", "Samantha"))).name).toBe("Sam");
    expect(profileIdentity(profile(field("display_name", "  "), field("given_name", "Ada"), field("family_name", "Lovelace")))).toMatchObject({
      name: "Ada Lovelace",
      initials: "AL",
    });
    expect(profileIdentity(profile(field("family_name", "Lovelace"))).name).toBe("Lovelace");
    expect(profileIdentity(profile(field("display_name", "Hidden", false)))).toMatchObject({ name: null, initials: null });
    expect(profileIdentity(profile())).toEqual({ name: null, initials: null, managedPhoto: false, pictureUrl: null });
  });

  it("uses an uploaded photo or an HTTPS provider photo only", () => {
    expect(profileIdentity({ fields: [], managedPhoto: true }).managedPhoto).toBe(true);
    expect(profileIdentity(profile(field("picture_url", "https://photos.example/a.png"))).pictureUrl).toBe("https://photos.example/a.png");
    expect(profileIdentity(profile(field("picture_url", "http://photos.example/a.png"))).pictureUrl).toBeNull();
    expect(profileIdentity(profile(field("picture_url", "javascript:alert(1)"))).pictureUrl).toBeNull();
  });
});
