import './install';
import { showStrip } from './notice';

// The address on its own would ask for a sign-in, so it opens the busy project.
if (location.pathname === '/') history.replaceState(null, '', '/projects/lantern');
showStrip();
void import('../src/main');
