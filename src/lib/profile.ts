import type { CurrentAppProfile } from "@haakco/custd-sdk";

/** What the header shows for the signed-in person; null fields are left out, never guessed. */
export type ProfileIdentity = {
  name: string | null;
  initials: string | null;
  /** True when Custd holds an uploaded photo, read with `CurrentAppProfileClient.readPhoto`. */
  managedPhoto: boolean;
  /** A photo from the sign-in provider, used only when it is an HTTPS URL. */
  pictureUrl: string | null;
};

const PROFILE_FIELDS = {
  displayName: "display_name",
  givenName: "given_name",
  familyName: "family_name",
  pictureUrl: "picture_url",
} as const;

function fieldValue(profile: CurrentAppProfile, key: string): string {
  const field = profile.fields.find((candidate) => candidate.fieldKey === key);
  return field?.present ? (field.value ?? "").trim() : "";
}

function httpsUrl(value: string): string | null {
  if (!URL.canParse(value)) return null;
  return new URL(value).protocol === "https:" ? value : null;
}

function initialsOf(name: string): string | null {
  const words = name.split(/\s+/).filter(Boolean);
  const letters = [words[0], words.length > 1 ? words.at(-1) : undefined]
    .map((word) => (word ? Array.from(word)[0]?.toLocaleUpperCase() : undefined))
    .filter(Boolean);
  return letters.length ? letters.join("") : null;
}

/** Display name, else given and family name; the photo Custd or the sign-in provider holds. */
export function profileIdentity(profile: CurrentAppProfile): ProfileIdentity {
  const fullName = [fieldValue(profile, PROFILE_FIELDS.givenName), fieldValue(profile, PROFILE_FIELDS.familyName)]
    .filter(Boolean)
    .join(" ");
  const name = fieldValue(profile, PROFILE_FIELDS.displayName) || fullName || null;
  return {
    name,
    initials: name ? initialsOf(name) : null,
    managedPhoto: profile.managedPhoto === true,
    pictureUrl: httpsUrl(fieldValue(profile, PROFILE_FIELDS.pictureUrl)),
  };
}
