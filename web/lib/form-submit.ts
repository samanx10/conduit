import { type FormEvent, startTransition } from "react";

type SubmitEventLike = Pick<FormEvent<HTMLFormElement>, "preventDefault" | "currentTarget" | "nativeEvent">;

/**
 * An onSubmit handler that runs a useActionState action without React's form
 * reset. With `<form action={…}>` React clears every uncontrolled field once the
 * action returns, even when it returns a validation error: the email someone
 * typed is gone, and controlled selects and radios show their first option while
 * the component's state (and the hint under them) still says otherwise. Forms that
 * use this reset themselves on success.
 */
export function submitKeepingValues(
  dispatch: (data: FormData) => void,
  read: (form: HTMLFormElement, submitter: HTMLElement | null) => FormData = (form, submitter) =>
    new FormData(form, submitter),
  run: (fn: () => void) => void = startTransition,
) {
  return (event: SubmitEventLike) => {
    event.preventDefault();
    const submitter = (event.nativeEvent as SubmitEvent | undefined)?.submitter ?? null;
    const data = read(event.currentTarget, submitter);
    run(() => dispatch(data));
  };
}
