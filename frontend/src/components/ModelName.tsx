// ModelName shows a model without its provider and family prefixes, and the whole ID on hover.

import { modelName } from "../formatting";

export default function ModelName(props: { model: string }) {
  const name = () => modelName(props.model);
  return <span title={name().prefixed ? props.model : undefined}>{name().short}</span>;
}
