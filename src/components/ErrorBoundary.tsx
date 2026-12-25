import { Component, type ReactNode } from "react";

export interface ErrorBoundaryProps {
  readonly children: ReactNode;
  readonly onReset?: (() => void) | undefined;
}

interface ErrorBoundaryState {
  readonly hasError: boolean;
  readonly message: string;
}

const INITIAL_STATE: ErrorBoundaryState = {
  hasError: false,
  message: "",
};

/** Catches render errors across routes and offers recovery instead of a blank page. */
export class ErrorBoundary extends Component<
  ErrorBoundaryProps,
  ErrorBoundaryState
> {
  override state: ErrorBoundaryState = INITIAL_STATE;

  static getDerivedStateFromError(error: unknown): ErrorBoundaryState {
    const message =
      error instanceof Error && error.message.trim().length > 0
        ? error.message
        : "An unexpected error occurred while displaying this page.";
    return { hasError: true, message };
  }

  private readonly handleReset = (): void => {
    this.setState(INITIAL_STATE);
    this.props.onReset?.();
  };

  override render(): ReactNode {
    if (!this.state.hasError) {
      return this.props.children;
    }

    return (
      <main className="page">
        <div className="notice notice--error" role="alert">
          <h1>Something went wrong</h1>
          <p>{this.state.message}</p>
          <div className="button-row">
            <button
              type="button"
              className="button button--primary"
              onClick={this.handleReset}
            >
              Retry
            </button>
            <a className="button" href="/">
              Go home
            </a>
          </div>
        </div>
      </main>
    );
  }
}
