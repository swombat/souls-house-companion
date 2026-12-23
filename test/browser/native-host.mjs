// Chrome launches the generated executable wrapper. stdout is binary protocol only.
import { createConnection } from 'node:net';

const socket = createConnection(process.env.MIRA_TEST_NATIVE_SOCKET);
socket.on('error', (error) => {
  process.stderr.write(`fixture native socket: ${error.code}\n`);
  process.exit(1);
});
socket.on('close', () => process.exit());
process.stdin.pipe(socket);
socket.pipe(process.stdout);
