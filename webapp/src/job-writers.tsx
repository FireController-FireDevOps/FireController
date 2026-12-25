import { Link } from 'react-router';
import { WorkerName } from './record-names';
import type { Job, JobWriter } from './types';
import { useWorkspace } from './workspace';

/** Who made the job, and who last changed its brief when that was someone else. */
export function JobWriters({ job }: { job: Job }) {
  const { created_by: creator, instructions_by: editor } = job;
  return (
    <>
      <Writer label="Created by" value={creator} />
      {!sameWriter(creator, editor) && <Writer label="Brief last changed by" value={editor} />}
    </>
  );
}

function sameWriter(one?: JobWriter, other?: JobWriter): boolean {
  if (one?.worker_id && other?.worker_id) return one.worker_id === other.worker_id;
  return one?.writer === other?.writer;
}

function Writer({ label, value }: { label: string; value?: JobWriter }) {
  const { home } = useWorkspace();
  if (!value || value.writer === 'unknown') return null;
  return (
    <div>
      <dt>{label}</dt>
      <dd>
        {value.worker_id ? (
          <Link to={`${home}/workers/${encodeURIComponent(value.worker_id)}`}>
            <WorkerName id={value.worker_id} />
          </Link>
        ) : value.writer === 'coordinator' ? (
          'The coordinator'
        ) : (
          'Another worker'
        )}
      </dd>
    </div>
  );
}
