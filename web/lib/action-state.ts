/** What a form's server action returns to useActionState: an error to show, or nothing. */
export type ActionState = { error: string | null };

export type FormAction = (prev: ActionState, form: FormData) => Promise<ActionState>;
