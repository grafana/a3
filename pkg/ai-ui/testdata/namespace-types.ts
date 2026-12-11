// Compile against the pinned SDK with tsc --noEmit --strict --skipLibCheck
// --module NodeNext --target ES2022 namespace-types.ts.
import { jsonSchema, validateUIMessages } from "ai";
import type { UIMessage, DataUIPart } from "ai";

type NoticeData = { message: string };
type NoticeParts = { notice: NoticeData; "a3.notice": NoticeData };
type NoticeMessage = UIMessage<unknown, NoticeParts>;
const library: DataUIPart<NoticeParts> = { type: "data-a3.notice", data: { message: "library" } };
const application: DataUIPart<NoticeParts> = { type: "data-notice", data: { message: "application" } };
// @ts-expect-error Dotted names remain literal; a hyphen is a different key.
const wrongName: DataUIPart<NoticeParts> = { type: "data-a3-notice", data: { message: "wrong" } };
const message: NoticeMessage = { id: "typed", role: "assistant", parts: [application, library] };
void validateUIMessages<NoticeMessage>({ messages: [message], dataSchemas: {
  notice: jsonSchema<NoticeData>({ type: "object" }),
  "a3.notice": jsonSchema<NoticeData>({ type: "object" }),
} });
void wrongName;
