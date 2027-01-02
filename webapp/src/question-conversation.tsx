import { EditorialMarkdown } from './editorial-markdown';
import { FileList } from './job-files';
import { Message } from './question-zones';
import type { JobFile, JobQuestion } from './types';

export function QuestionConversation({
  question,
  projectId,
  files = [],
  me,
  sent,
}: {
  question: JobQuestion;
  projectId: string;
  files?: JobFile[];
  me?: string;
  sent?: { answer: string; picked: boolean; at: string };
}) {
  const attached = files.filter((file) => file.question_id === question.id);
  const last = question.replies.at(-1);
  const answer = sent
    ? sent.picked
      ? sent.answer
      : undefined
    : question.state === 'answered' && last?.writer === 'user'
      ? last.body
      : undefined;
  const choices = question.options;
  const reference = sent || question.state !== 'open';
  const previews = <FileList files={attached} projectId={projectId} />;
  return (
    <div className="question-thread">
      <Message name="Agent asked" at={question.created_at}>
        <p className="question-text">{question.question}</p>
        {question.detail && <EditorialMarkdown>{question.detail}</EditorialMarkdown>}
        {reference
          ? (attached.length > 0 || choices.length > 0) && (
              <details className="question-reference">
                <summary>
                  {[
                    choices.length && choices.length + ' choices',
                    attached.length && attached.length + (attached.length === 1 ? ' file' : ' files'),
                  ]
                    .filter(Boolean)
                    .join(' and ')}
                </summary>
                {choices.length > 0 && (
                  <ul>
                    {choices.map((choice) => (
                      <li key={choice}>
                        {choice}
                        {choice === answer && <strong>　✓ Selected</strong>}
                      </li>
                    ))}
                  </ul>
                )}
                {previews}
              </details>
            )
          : previews}
      </Message>
      {question.earlier_replies > 0 && (
        <p className="question-meta question-earlier">
          {question.earlier_replies === 1 ? '1 earlier reply' : `${question.earlier_replies} earlier replies`} not shown
        </p>
      )}
      {question.replies.map((reply, index) => {
        const person = reply.writer === 'user';
        const name = person ? (
          <>
            <strong>{me && me === reply.user_id ? 'You' : reply.name}</strong> wrote
          </>
        ) : (
          'Agent replied'
        );
        return (
          <Message key={index} at={reply.created_at} name={name} own={person}>
            <EditorialMarkdown>{reply.body}</EditorialMarkdown>
          </Message>
        );
      })}
      {sent && (
        <Message name={sent.picked ? 'You chose' : 'You wrote'} at={sent.at} own>
          <p className="question-text">{sent.answer}</p>
        </Message>
      )}
    </div>
  );
}
