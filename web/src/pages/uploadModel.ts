/** Files that can be a scan: for these an empty text layer may be cured by scan recognition. */
const scanLike = new Set(["pdf", "png", "jpg", "jpeg", "gif", "webp", "tif", "tiff", "bmp"]);

export function canBeScan(fileName: string): boolean {
  const dot = fileName.lastIndexOf(".");
  return dot >= 0 && scanLike.has(fileName.slice(dot + 1).toLowerCase());
}

/** The error code to show for a document: "no text" in a plain text or Word file is not about scans. */
export function documentErrorCode(code: string, fileName: string): string {
  return code === "no_text" && !canBeScan(fileName) ? "no_text_plain" : code;
}

/** A reason from the server («the file is empty») as a sentence of its own. */
export function reasonSentence(reason: string): string {
  const r = reason.trim().replace(/[.!]+$/, "");
  if (!r) return "";
  return r.charAt(0).toUpperCase() + r.slice(1) + ".";
}
