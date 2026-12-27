// Types 3D-model parsing failures by the cause users can act on, with the parser's text as technical detail.

/**
 * ModelFailure is the cause of a failed 3D-model load: a damaged or truncated file, a file with no model in it, a model
 * past a viewer limit, or a format or feature that the viewer does not read.
 */
export type ModelFailure = "corrupt" | "empty" | "tooLarge" | "unsupported";

/**
 * ModelError is a 3D-model file that the viewer cannot show. Its message is the parser's English text, which
 * errorMessage shows as technical detail; failure picks the cause that users read.
 */
export class ModelError extends Error {
  constructor(
    readonly failure: ModelFailure,
    detail: string,
    // limitBytes is the size limit that a tooLarge failure exceeds, when the limit counts bytes.
    readonly limitBytes: number | null,
  ) {
    super(detail);
    this.name = "ModelError";
  }
}

/** Runs a third-party parser, such as Three.js's STL loader, and reports what it throws as a corrupt file. */
export function parseWith<T>(parse: () => T): T {
  try {
    return parse();
  } catch (error) {
    if (error instanceof ModelError) throw error;
    throw new ModelError("corrupt", error instanceof Error ? error.message : String(error), null);
  }
}
