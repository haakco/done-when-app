import { CurrentAppProfileClient } from "@haakco/custd-sdk";
import { useQuery } from "@tanstack/react-query";
import { useState } from "react";
import { profileIdentity, type ProfileIdentity } from "../lib/profile";
import type { SessionAccount } from "./Session";

type HeaderProfile = ProfileIdentity & { photoSrc: string | null };

/** Five minutes: a name changed in Account settings comes back with a fresh page load. */
const PROFILE_STALE_MS = 300_000;

function dataUrl(photo: Blob): Promise<string> {
  return new Promise((resolve, reject) => {
    const reader = new FileReader();
    reader.onload = () => {
      if (typeof reader.result === "string") resolve(reader.result);
      else reject(new Error("photo could not be read"));
    };
    reader.onerror = () => { reject(reader.error ?? new Error("photo could not be read")); };
    reader.readAsDataURL(photo);
  });
}

async function readHeaderProfile(account: SessionAccount): Promise<HeaderProfile> {
  const client = new CurrentAppProfileClient({ apiBaseUrl: account.apiBaseUrl, accessToken: account.accessToken });
  const identity = profileIdentity(await client.read());
  const uploaded = identity.managedPhoto ? await client.readPhoto().then(dataUrl).catch(() => null) : null;
  return { ...identity, photoSrc: uploaded ?? identity.pictureUrl };
}

/**
 * Who is signed in: their name and photo, or initials, from the released SDK's profile read.
 * While it loads, or when the read fails or holds no name or photo, it shows nothing.
 */
export function AccountIdentity({ account }: { account: SessionAccount }) {
  const profile = useQuery({
    queryKey: ["current-profile"],
    queryFn: () => readHeaderProfile(account),
    staleTime: PROFILE_STALE_MS,
    // Dropped as soon as the header stops showing it, so the next person to sign in never sees it.
    gcTime: 0,
  });
  const [photoFailed, setPhotoFailed] = useState(false);
  const data = profile.data;
  if (!data) return null;
  const photoSrc = photoFailed ? null : data.photoSrc;
  if (!data.name && !photoSrc) return null;
  return (
    <li className="account-identity">
      {photoSrc ? (
        <img
          className="avatar"
          src={photoSrc}
          alt={data.name ? "" : "Your profile photo"}
          referrerPolicy="no-referrer"
          onError={() => { setPhotoFailed(true); }}
        />
      ) : (
        <span className="avatar" aria-hidden="true">{data.initials}</span>
      )}
      {data.name && (
        <span className="account-identity__name">
          <span className="visually-hidden">Signed in as </span>
          {data.name}
        </span>
      )}
    </li>
  );
}
