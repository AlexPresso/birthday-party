const storageKey = "birthday-party:dismissed-uploads";
const uploadId = /^[0-9a-f]{8}(?:-[0-9a-f]{4}){3}-[0-9a-f]{12}$/i;

/**
 * How many dismissed uploads are remembered: a whole queue of this tab plus
 * the 150 jobs the server may still list, so none comes back after a reload.
 */
export const dismissalLimit = 650;
// An upload ID is 36 characters, quoted and followed by a comma.
const storedLimit = dismissalLimit * 39 + 2;

function validIds(value: unknown): string[] {
  if (!Array.isArray(value)) return [];
  const ids = value.filter(
    (id): id is string => typeof id === "string" && uploadId.test(id),
  );
  return [...new Set(ids)].slice(-dismissalLimit);
}

export function restoreUploadDismissals(
  storage?: Pick<Storage, "getItem">,
): string[] {
  try {
    const raw = (storage ?? window.sessionStorage).getItem(storageKey);
    // Do not parse stored input larger than our bounded list.
    if (!raw || raw.length > storedLimit) return [];
    return validIds(JSON.parse(raw));
  } catch {
    return [];
  }
}

export function storeUploadDismissals(
  ids: string[],
  storage?: Pick<Storage, "setItem">,
) {
  try {
    (storage ?? window.sessionStorage).setItem(
      storageKey,
      JSON.stringify(validIds(ids)),
    );
  } catch {
    // Dismissal still works for this mounted provider when storage is unavailable.
  }
}
