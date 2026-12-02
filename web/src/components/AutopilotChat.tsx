import { useAutopilotCommand } from "@/hooks/autopilot";
import { autopilotTerminal, type AutopilotMessage, type AutopilotSnapshot } from "@/types/autopilot";
import { roleLabels } from "@/utils/autopilotRoles";
import { useState } from "react";
import { AutopilotCommandStatus } from "./AutopilotControls";

function QuestionAnswer({
    question,
    snapshot,
    disabled,
}: {
    question: AutopilotMessage;
    snapshot: AutopilotSnapshot;
    disabled: boolean;
}) {
    const answer = useAutopilotCommand("answers", snapshot.task.id, question.id);
    const [text, setText] = useState("");
    const child = snapshot.delegations.find((row) => row.id === question.origin_delegation_id);
    const role = snapshot.steps.find((row) => row.id === child?.step_id)?.role;
    const origin = role ? (roleLabels[role as keyof typeof roleLabels] ?? role) : "Planner";
    return (
        <div className="border-l-2 border-primary pl-3 space-y-2">
            <p className="text-xs font-semibold">{origin} question</p>
            <p className="text-sm whitespace-pre-wrap break-words">{question.text}</p>
            <form
                className="space-y-2"
                onSubmit={(event) => {
                    event.preventDefault();
                    void answer
                        .submit({
                            expected_revision: snapshot.task.revision,
                            question_id: question.id,
                            text: text.trim(),
                        })
                        .then(() => setText(""))
                        .catch(() => {});
                }}
            >
                <label className="text-xs block">
                    Answer this question
                    <textarea
                        aria-label={`Answer question ${question.id}`}
                        className="textarea textarea-bordered w-full mt-1"
                        required
                        maxLength={4096}
                        value={text}
                        disabled={disabled || answer.pending || answer.unknown || answer.attempt?.phase === "accepted"}
                        onChange={(event) => setText(event.target.value)}
                    />
                </label>
                <button
                    className="btn btn-primary btn-sm"
                    disabled={
                        disabled ||
                        !text.trim() ||
                        answer.pending ||
                        answer.unknown ||
                        answer.attempt?.phase === "accepted"
                    }
                    type="submit"
                >
                    Send answer
                </button>
            </form>
            <AutopilotCommandStatus command={answer} label="Answer" />
        </div>
    );
}

export function AutopilotChat({ snapshot }: { snapshot: AutopilotSnapshot }) {
    const command = useAutopilotCommand("messages", snapshot.task.id),
        [text, setText] = useState("");
    const answered = new Set(snapshot.messages.filter((row) => row.kind === "answer").map((row) => row.question_id));
    const questions = snapshot.messages.filter((row) => row.kind === "question" && !answered.has(row.id));
    const disabled = snapshot.stop_requested || autopilotTerminal(snapshot.task.state);
    return (
        <section aria-label="Task conversation" className="min-w-0 rounded-box border border-base-300 p-4 space-y-4">
            <h2 className="font-semibold text-lg">Conversation</h2>
            {questions.length > 0 && (
                <section aria-label="Questions needing an answer" className="space-y-4">
                    <h3 className="font-semibold text-sm">Your input is needed</h3>
                    {questions.map((question) => (
                        <QuestionAnswer key={question.id} question={question} snapshot={snapshot} disabled={disabled} />
                    ))}
                </section>
            )}
            <ol aria-label="Saved conversation" className="max-h-96 overflow-auto space-y-3">
                {snapshot.messages.slice(-128).map((message) => (
                    <li key={message.id} className="bg-base-200 rounded-box p-3 text-sm">
                        <p className="text-xs font-semibold capitalize mb-1">
                            {message.kind}
                            {message.applied ? " · applied" : ""}
                        </p>
                        <p className="whitespace-pre-wrap break-words">{message.text}</p>
                    </li>
                ))}
                {snapshot.turns
                    .slice(-32)
                    .filter((turn) => turn.reply || turn.failure)
                    .map((turn) => (
                        <li key={turn.id} className="bg-base-200 rounded-box p-3 text-sm">
                            <p className="text-xs font-semibold mb-1">Planner · {turn.status}</p>
                            {turn.reply && <p className="whitespace-pre-wrap break-words">{turn.reply}</p>}
                            {turn.failure && (
                                <p role="alert" className="text-warning whitespace-pre-wrap break-words">
                                    {turn.failure.code}: {turn.failure.message}
                                </p>
                            )}
                        </li>
                    ))}
            </ol>
            <form
                className="space-y-2"
                onSubmit={(event) => {
                    event.preventDefault();
                    void command
                        .submit({ expected_revision: snapshot.task.revision, text: text.trim() })
                        .then(() => setText(""))
                        .catch(() => {});
                }}
            >
                <label className="block text-sm">
                    Message Planner
                    <textarea
                        aria-label="Message Planner"
                        className="textarea textarea-bordered mt-1 w-full"
                        rows={2}
                        required
                        maxLength={4096}
                        value={text}
                        disabled={disabled || command.pending || command.unknown}
                        onChange={(event) => setText(event.target.value)}
                    />
                </label>
                <button
                    className="btn btn-sm"
                    type="submit"
                    disabled={disabled || !text.trim() || command.pending || command.unknown}
                >
                    Send message
                </button>
            </form>
            <AutopilotCommandStatus command={command} label="Message" />
        </section>
    );
}
