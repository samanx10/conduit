import { type ClassValue, clsx } from "clsx";
import { extendTailwindMerge } from "tailwind-merge";

// The theme defines its own type scale (globals.css). Without this, tailwind-merge
// would read `text-2xs` as a colour and drop it next to `text-fg`.
const twMerge = extendTailwindMerge({
  extend: {
    theme: { text: ["2xs", "13", "xs", "sm", "base", "lg", "xl", "2xl", "3xl"] },
  },
});

export function cn(...inputs: ClassValue[]) {
  return twMerge(clsx(inputs));
}
