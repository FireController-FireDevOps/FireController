import { afterEach, expect, it, vi } from 'vitest';
import { Api } from './api';

const project = { id: 'project_one', name: 'One', github_repository_id: 1, repository: 'owner/repo' };
const json = (value: unknown) =>
  new Response(JSON.stringify(value), { headers: { 'content-type': 'application/json' } });

afterEach(() => {
  vi.unstubAllGlobals();
});

// Someone who can change the project but doesn't manage it.
async function connected() {
  vi.stubGlobal('location', { origin: 'https://service.example' });
  vi.stubGlobal(
    'fetch',
    vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      if (String(input).endsWith('/instance')) return json({ instance_id: 'instance_one' });
      if (!String(input).endsWith('/browser-session')) return json(project);
      return json({
        session_id: JSON.parse(String(init?.body)).session_id,
        instance_id: 'instance_one',
        project_id: project.id,
        expires_at: '2099-01-01T00:00:00Z',
        allow_writes: true,
        can_edit_presentation: false,
      });
    }),
  );
  const api = new Api('PRIVATE_CREDENTIAL', project.id);
  await api.connect();
  await api.startBrowserSession();
  return api;
}

it('lets someone who doesn’t manage the project use everything in their own inbox', async () => {
  const api = await connected();
  const sent: string[] = [];
  const reply = (value: unknown) =>
    vi.stubGlobal(
      'fetch',
      vi.fn(async (input: RequestInfo | URL) => {
        sent.push(new URL(String(input)).pathname.replace(`/api/v1/projects/${project.id}/`, ''));
        return json(value);
      }),
    );

  reply({ id: 'user_one', name: 'Sam' });
  await expect(api.changeName({ name: 'Sam' }, 'action_name')).resolves.toMatchObject({ name: 'Sam' });
  reply({ id: 'question_one', job_id: 'job_one', revision: 2, state: 'answered', outcome: 'delivered' });
  await api.answerQuestion(
    { projectId: project.id, questionId: 'question_one', expectedRevision: 1, option: 'Yes' },
    'action_answer',
  );
  reply({ id: 'device_one' });
  await api.changeQuestionDevice({ remove: 'device_one' }, 'action_device');

  expect(sent).toEqual(['my-profile', 'my-questions/question_one/answers', 'question-devices/device_one/remove']);
  api.close();
});

it('reads earlier questions a page at a time and refuses a page that leads back to itself', async () => {
  const api = await connected();
  const sent: string[] = [];
  vi.stubGlobal(
    'fetch',
    vi.fn(async (input: RequestInfo | URL) => {
      sent.push(new URL(String(input)).search);
      return json({ items: [], cursor: 'older', has_more: true });
    }),
  );
  await expect(api.myQuestionHistory()).resolves.toMatchObject({ cursor: 'older' });
  await expect(api.myQuestionHistory('older')).rejects.toMatchObject({ code: 'invalid_response' });
  expect(sent).toEqual(['?view=history', '?view=history&cursor=older']);
  api.close();
});
