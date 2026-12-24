import { toNextJsHandler } from "better-auth/next-js";

import { auth } from "@/lib/auth";
import { markFailedAuthEmail } from "@/lib/auth-email";

const handler = toNextJsHandler(auth);

export const GET = handler.GET;
// Sign-up and sign-in say so when their email couldn't be sent.
export const POST = markFailedAuthEmail(handler.POST);
