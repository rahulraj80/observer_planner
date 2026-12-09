// modelLabel - how the Health reports name a row's model (T28b). Pure, no
// imports, so the node test runner loads it as it is.

/** modelLabel names a report row's model. The proxy records the model the
 *  request asked for; a request it could not read (not JSON, no model
 *  field) leaves it empty, so the reports say "(unknown model)" instead of
 *  an empty cell. */
export function modelLabel(model: string | null | undefined): string {
  return model && model.trim() ? model : "(unknown model)";
}
