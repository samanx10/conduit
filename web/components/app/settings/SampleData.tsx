import { getSampleDirectory } from "@/lib/governance";

import { SampleDataForm } from "./SampleDataForm";

/**
 * Settings → Sample data (audit CPR-16). lookup_user and reset_password read
 * a directory of people; a new workspace has none. This adds a fictional
 * company's people and accounts (every row tagged as a sample) or removes
 * them again, leaving any real rows alone.
 */
export async function SampleData() {
  const status = await getSampleDirectory();
  if (!status.ok) {
    return <p className="rounded-md border border-line p-4 text-sm text-muted">Gateway not reachable ({status.error}).</p>;
  }
  return <SampleDataForm people={status.data.people} accounts={status.data.accounts} />;
}
