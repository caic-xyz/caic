// ChartDataTable lists the exact values behind a chart.

import { Index } from "solid-js";

import styles from "./ChartDataTable.module.css";
import Table from "./Table";

export default function ChartDataTable(props: {
  label: string;
  columns: readonly string[];
  rows: readonly (readonly string[])[];
  // textColumns lists the indexes of columns holding text, which read from the
  // left; the others hold numbers.
  textColumns?: readonly number[];
  // updatingColumns lists the indexes of columns whose values are refreshing.
  updatingColumns?: readonly number[];
}) {
  const align = (i: number) => (props.textColumns?.includes(i) ? "text" : undefined);
  return (
    <Table class={styles.table} dense short label={props.label}>
      <thead>
        <tr>
          <Index each={props.columns}>
            {(column, i) => (
              <th scope="col" data-align={align(i)}>
                {column()}
              </th>
            )}
          </Index>
        </tr>
      </thead>
      <tbody>
        <Index each={props.rows}>
          {(row) => (
            <tr>
              <Index each={row()}>
                {(cell, i) => (
                  <td
                    data-align={align(i)}
                    class={props.updatingColumns?.includes(i) ? "updating-value" : undefined}
                    aria-busy={props.updatingColumns?.includes(i) ? "true" : undefined}
                  >
                    {cell()}
                  </td>
                )}
              </Index>
            </tr>
          )}
        </Index>
      </tbody>
    </Table>
  );
}
