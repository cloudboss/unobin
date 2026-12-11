import * as vscode from 'vscode';
import {
  LanguageClient,
  LanguageClientOptions,
  ServerOptions,
} from 'vscode-languageclient/node';

let client: LanguageClient | undefined;
let watchers: vscode.FileSystemWatcher[] = [];
let lifecycleChain: Promise<void> = Promise.resolve();

export function buildServerOptions(unobinPath: string): ServerOptions {
  return {
    command: unobinPath,
    args: ['lsp'],
  };
}

function createWatchers(): vscode.FileSystemWatcher[] {
  return [
    vscode.workspace.createFileSystemWatcher('**/*.ub'),
    vscode.workspace.createFileSystemWatcher('**/*.go'),
    vscode.workspace.createFileSystemWatcher('**/go.mod'),
    vscode.workspace.createFileSystemWatcher('**/project.ub'),
    vscode.workspace.createFileSystemWatcher('**/project-lock.ub'),
  ];
}

function disposeWatchers(): void {
  const previous = watchers;
  watchers = [];
  for (const watcher of previous) {
    watcher.dispose();
  }
}

function buildClientOptions(fileEvents: vscode.FileSystemWatcher[]): LanguageClientOptions {
  return {
    documentSelector: [{ scheme: 'file', language: 'unobin' }],
    synchronize: {
      fileEvents,
    },
  };
}

function configuredUnobinPath(): string {
  return vscode.workspace.getConfiguration('unobin').get<string>('path', 'unobin');
}

async function stopLanguageServer(): Promise<void> {
  const previous = client;
  client = undefined;
  disposeWatchers();
  if (previous !== undefined) {
    await previous.stop();
  }
}

async function startLanguageServer(): Promise<void> {
  const serverOptions = buildServerOptions(configuredUnobinPath());
  watchers = createWatchers();
  const clientOptions = buildClientOptions(watchers);
  const next = new LanguageClient('unobin', 'Unobin', serverOptions, clientOptions);
  client = next;
  try {
    await next.start();
  } catch (err) {
    if (client === next) {
      client = undefined;
      disposeWatchers();
    }
    throw err;
  }
}

export function restartLanguageServer(
  _context?: vscode.ExtensionContext,
): Promise<void> {
  const next = lifecycleChain.then(async () => {
    await stopLanguageServer();
    await startLanguageServer();
  });
  lifecycleChain = next.catch(() => undefined);
  return next;
}

export function activate(context: vscode.ExtensionContext): void {
  context.subscriptions.push(
    vscode.commands.registerCommand('unobin.restartLanguageServer', () => {
      void restartLanguageServer(context);
    }),
    vscode.workspace.onDidChangeConfiguration((event) => {
      if (event.affectsConfiguration('unobin.path')) {
        void restartLanguageServer(context);
      }
    }),
    new vscode.Disposable(() => {
      void deactivate();
    }),
  );
  lifecycleChain = lifecycleChain
    .then(() => startLanguageServer())
    .catch(() => undefined);
}

export function deactivate(): Thenable<void> | undefined {
  const next = lifecycleChain.then(() => stopLanguageServer());
  lifecycleChain = next.catch(() => undefined);
  return next;
}
