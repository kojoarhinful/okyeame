// Shapes of the data returned by the Okyeame server and desktop app.
export interface Segment {
    speaker?: string;
    text: string;
}
export interface Question {
    id: string;
    question_text: string;
    answer: string;
}
export interface ActionItem {
    task: string;
    owner?: string;
    deadline?: string;
}
export interface Analysis {
    summary?: string;
    decisions?: {text: string; status?: string}[];
    action_items?: ActionItem[];
    unanswered_questions?: string[];
}
export interface Recap {
    subject?: string;
    body?: string;
    sent_at?: string;
    sent_to?: string;
    send_count?: number;
}
export interface Summary {
    id: string;
    title: string;
    status: string;
    started_at: string;
    duration_sec?: number;
    preview?: string;
}
export interface Meeting extends Summary {
    segments?: Segment[];
    interim?: Record<string, Segment>;
    questions?: Question[];
    analysis?: Analysis;
    recap?: Recap;
    warnings?: string[];
}
export interface AppState {
    recording?: boolean;
    meeting?: string;
    problem?: string;
    saving?: string[];
    unsaved?: string;
    has_token?: boolean;
    server?: string;
}
