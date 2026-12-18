/*-------------------------------------------------------------------------
 *
 * pgEdge AI DBA Workbench
 *
 * Copyright (c) 2025 - 2026, pgEdge, Inc.
 * This software is released under The PostgreSQL License
 *
 *-------------------------------------------------------------------------
 */

import type React from 'react';
import { useMemo } from 'react';
import Box from '@mui/material/Box';
import Typography from '@mui/material/Typography';
import Chip from '@mui/material/Chip';
import { alpha, useTheme } from '@mui/material/styles';
import type { Theme } from '@mui/material/styles';
import ReactMarkdown from 'react-markdown';
import remarkGfm from 'remark-gfm';
import { Prism as SyntaxHighlighter } from 'react-syntax-highlighter';
import { oneDark, oneLight } from 'react-syntax-highlighter/dist/esm/styles/prism';
import type { ThemeMode } from '../../types/theme';
import type { ToolActivity } from './ToolStatus';
import { getToolDisplayName } from '../../utils/toolDisplayNames';
import {
    createCleanTheme,
    extractLanguage,
    isSqlCodeBlock,
} from '../shared/MarkdownExports';
import CopyCodeButton from '../shared/CopyCodeButton';
import { getCodeBlockButtonGroupSx } from '../shared/markdownStyles';
import ChatSqlCodeBlock from './ChatSqlCodeBlock';
import { collectReplyTargets } from './chatSqlTarget';
import ReplyTargetsContext from './replyTargetsContext';

// ---------------------------------------------------------------------------
// Types
// ---------------------------------------------------------------------------

export interface ContentBlock {
    type: 'text' | 'tool_use' | 'tool_result';
    text?: string;
    name?: string;
    content?: string;
}

export interface ChatMessageData {
    role: 'user' | 'assistant' | 'system';
    /**
     * In an error reply, the last text block is the error and any
     * earlier ones are text the model wrote before it.
     */
    content: string | ContentBlock[];
    timestamp?: string;
    isError?: boolean;
    activity?: ToolActivity[];
}

// ---------------------------------------------------------------------------
// Style constants and style-getter functions
// ---------------------------------------------------------------------------

const sxMonoFont = {
    fontFamily: '"JetBrains Mono", "SF Mono", monospace',
};

const sxTimestamp = {
    color: 'text.disabled',
    mt: 0.5,
};

const sxToolChipsRow = {
    display: 'flex',
    flexWrap: 'wrap',
    gap: 0.5,
    mt: 0.75,
};

const sxToolChip = {
    height: 20,
    fontSize: '1rem',
    fontWeight: 500,
};

const getMessageContainerSx = (role: ChatMessageData['role']) => ({
    display: 'flex',
    flexDirection: 'column',
    alignItems: role === 'user'
        ? 'flex-end'
        : role === 'system'
            ? 'center'
            : 'flex-start',
    mb: 1.5,
    px: 1,
});

const getUserBubbleSx = (theme: Theme) => ({
    maxWidth: '85%',
    px: 2,
    py: 1.25,
    borderRadius: 2,
    borderBottomRightRadius: 4,
    bgcolor: alpha(theme.palette.primary.main, 0.15),
    color: theme.palette.text.primary,
});

// Long identifiers and URLs would otherwise run past the bubble edge.
// Every markdown element inherits this; fenced blocks set their own
// white-space and tables reset it.
const getAssistantBubbleSx = (theme: Theme) => ({
    maxWidth: '92%',
    wordBreak: 'break-word',
    px: 2,
    py: 1.25,
    borderRadius: 2,
    borderBottomLeftRadius: 4,
    bgcolor: theme.palette.mode === 'dark'
        ? alpha(theme.palette.background.paper, 0.6)
        : theme.palette.background.paper,
    border: '1px solid',
    borderColor: theme.palette.divider,
});

const getSystemBubbleSx = (theme: Theme) => ({
    maxWidth: '90%',
    px: 2,
    py: 0.75,
    borderRadius: 2,
    bgcolor: alpha(theme.palette.grey[500], 0.08),
});

const sxErrorAfterReply = { mt: 0.75 };

const getErrorBubbleSx = (theme: Theme) => ({
    maxWidth: '85%',
    px: 2,
    py: 1.25,
    borderRadius: 2,
    borderBottomLeftRadius: 4,
    bgcolor: alpha(theme.palette.error.main, 0.08),
    border: '1px solid',
    borderColor: alpha(theme.palette.error.main, 0.2),
});

const getUserTextSx = {
    lineHeight: 1.6,
    whiteSpace: 'pre-wrap',
    wordBreak: 'break-word',
};

const getSystemTextSx = (theme: Theme) => ({
    fontStyle: 'italic',
    color: theme.palette.text.secondary,
    lineHeight: 1.5,
    wordBreak: 'break-word',
});

const getErrorTextSx = (theme: Theme) => ({
    lineHeight: 1.6,
    whiteSpace: 'pre-wrap',
    color: theme.palette.mode === 'dark'
        ? theme.palette.error.light
        : theme.palette.error.dark,
    wordBreak: 'break-word',
});

// Markdown style getters (following AlertAnalysisDialog pattern)
const getMdH1Sx = (theme: Theme) => ({
    fontWeight: 600,
    color: theme.palette.secondary.main,
    fontSize: '1.125rem',
    mt: 1.5,
    mb: 0.75,
    pb: 0.5,
    borderBottom: '1px solid',
    borderColor: alpha(
        theme.palette.secondary.main,
        theme.palette.mode === 'dark' ? 0.2 : 0.15,
    ),
});

const getMdH2Sx = (theme: Theme) => ({
    fontWeight: 600,
    color: theme.palette.secondary.main,
    fontSize: '1.0625rem',
    mt: 1.5,
    mb: 0.75,
    pb: 0.5,
    borderBottom: '1px solid',
    borderColor: alpha(
        theme.palette.secondary.main,
        theme.palette.mode === 'dark' ? 0.2 : 0.15,
    ),
});

const sxMdH3 = {
    fontWeight: 600,
    color: 'text.primary',
    fontSize: '1rem',
    mt: 1.5,
    mb: 0.5,
};

const sxMdParagraph = {
    color: 'text.primary',
    lineHeight: 1.7,
    my: 0.75,
};

const sxMdList = {
    pl: 2.5,
    my: 1,
    '& li': {
        mb: 0.5,
        lineHeight: 1.6,
        color: 'text.primary',
    },
};

const sxMdUnorderedList = {
    ...sxMdList,
    listStyleType: 'disc',
};

const sxMdStrong = { fontWeight: 600 };
const sxMdEm = { fontStyle: 'italic' };

const getMdInlineCodeSx = (theme: Theme) => ({
    ...sxMonoFont,
    fontSize: '1rem',
    bgcolor: theme.palette.mode === 'dark'
        ? alpha(theme.palette.grey[700], 0.6)
        : alpha(theme.palette.grey[200], 0.8),
    color: theme.palette.mode === 'dark'
        ? theme.palette.grey[200]
        : theme.palette.grey[700],
    px: 0.75,
    py: 0.25,
    borderRadius: 0.5,
});

const getMdCodeBlockWrapperSx = (theme: Theme) => ({
    my: 1,
    borderRadius: 1,
    overflow: 'hidden',
    border: '1px solid',
    borderColor: theme.palette.mode === 'dark'
        ? theme.palette.grey[700]
        : theme.palette.grey[200],
    '& pre': {
        margin: '0 !important',
        borderRadius: '0 !important',
    },
});

const getMdCodeBlockCustomStyle = (customBackground: string) => ({
    margin: 0,
    padding: '0.75rem',
    fontSize: '1rem',
    fontFamily: '"JetBrains Mono", "SF Mono", monospace',
    background: customBackground,
});

const getMdLinkSx = (theme: Theme) => ({
    color: theme.palette.mode === 'dark'
        ? theme.palette.secondary.light
        : theme.palette.secondary.dark,
    textDecoration: 'none',
    '&:hover': {
        textDecoration: 'underline',
    },
});

const getMdBlockquoteSx = (theme: Theme) => ({
    borderLeft: '3px solid',
    borderColor: theme.palette.secondary.main,
    pl: 1.5,
    ml: 0,
    my: 1,
    color: theme.palette.mode === 'dark'
        ? theme.palette.grey[400]
        : theme.palette.grey[500],
    fontStyle: 'italic',
});

// Wrapper around <table> that turns wide markdown tables into horizontally
// scrollable regions instead of letting them clip at the right edge of the
// chat bubble. Vertical overflow stays visible so tall tables still grow
// the bubble naturally. Combined with getMdTableSx (width: 'auto', minWidth:
// '100%') narrow tables look identical to the previous full-width layout.
const getMdTableContainerSx = () => ({
    display: 'block',
    width: '100%',
    maxWidth: '100%',
    overflowX: 'auto',
    overflowY: 'visible',
    // Smooth momentum scrolling on iOS / iPadOS Safari.
    WebkitOverflowScrolling: 'touch',
    my: 1,
    // Tables would inherit the bubble's break-word and squeeze their
    // cells instead of scrolling.
    wordBreak: 'normal',
});

const getMdTableSx = (theme: Theme) => ({
    // The wrapper provides horizontal scrolling; the table itself sizes to
    // its widest row and only stretches to fill the bubble (minWidth: 100%)
    // when its natural width is smaller than the container.
    width: 'auto',
    minWidth: '100%',
    borderCollapse: 'collapse',
    // Spacing lives on the container so the scrollbar tracks with the table.
    my: 0,
    '& th, & td': {
        border: '1px solid',
        borderColor: theme.palette.mode === 'dark'
            ? theme.palette.grey[700]
            : theme.palette.grey[200],
        p: 0.75,
        textAlign: 'left',
    },
    '& th': {
        bgcolor: theme.palette.mode === 'dark'
            ? alpha(theme.palette.grey[700], 0.5)
            : alpha(theme.palette.grey[100], 0.8),
        fontWeight: 600,
    },
});

// ---------------------------------------------------------------------------
// Helper: extract text from content blocks
// ---------------------------------------------------------------------------

const getContentText = (content: string | ContentBlock[]): string => {
    if (typeof content === 'string') {return content;}
    return content
        .filter((block) => block.type === 'text' && block.text)
        .map((block) => block.text)
        .join('\n');
};

/** Split an error reply into the model's text and the error. */
const splitErrorContent = (
    content: string | ContentBlock[],
): { modelText: string; errorText: string } => {
    if (typeof content === 'string') {
        return { modelText: '', errorText: content };
    }
    const texts = content
        .filter((block) => block.type === 'text' && block.text)
        .map((block) => block.text as string);
    return {
        modelText: texts.slice(0, -1).join('\n\n'),
        errorText: texts[texts.length - 1] ?? '',
    };
};

// ---------------------------------------------------------------------------
// Component
// ---------------------------------------------------------------------------

interface ChatMessageProps {
    message: ChatMessageData;
    mode: ThemeMode;
}

const ChatMessage: React.FC<ChatMessageProps> = ({ message, mode }) => {
    const theme = useTheme();
    const isDark = mode === 'dark';

    const textContent = getContentText(message.content);

    // Where this reply's tool calls ran, used to decide which server and
    // database its SQL blocks may be run on.
    const replyTargets = useMemo(
        () => collectReplyTargets(message.activity),
        [message.activity],
    );

    // Memoize markdown components following AlertAnalysisDialog pattern
    const markdownComponents = useMemo(
        () => ({
            h1: ({ children }: { children?: React.ReactNode }) => (
                <Typography variant="h5" sx={getMdH1Sx(theme)}>
                    {children}
                </Typography>
            ),
            h2: ({ children }: { children?: React.ReactNode }) => (
                <Typography variant="h6" sx={getMdH2Sx(theme)}>
                    {children}
                </Typography>
            ),
            h3: ({ children }: { children?: React.ReactNode }) => (
                <Typography variant="subtitle1" sx={sxMdH3}>
                    {children}
                </Typography>
            ),
            p: ({ children }: { children?: React.ReactNode }) => (
                <Typography variant="body2" sx={sxMdParagraph}>
                    {children}
                </Typography>
            ),
            ul: ({ children }: { children?: React.ReactNode }) => (
                <Box component="ul" sx={sxMdUnorderedList}>
                    {children}
                </Box>
            ),
            ol: ({ children }: { children?: React.ReactNode }) => (
                <Box component="ol" sx={sxMdList}>
                    {children}
                </Box>
            ),
            li: ({ children }: { children?: React.ReactNode }) => (
                <li>{children}</li>
            ),
            code: ({
                className,
                children,
                node: _node,
                ...props
            }: {
                className?: string;
                children?: React.ReactNode;
                node?: { position?: unknown };
                [key: string]: unknown;
            }) => {
                // react-markdown v10 passes no `inline` prop. A non-empty
                // fenced block's text ends in '\n', which inline code
                // cannot contain, so test before stripping it.
                const language = extractLanguage(className);
                const rawCode = String(children);
                const codeString = rawCode.replace(/\n$/, '');
                const isInline = !language && !rawCode.includes('\n');

                if (isInline) {
                    return (
                        <Box component="code" sx={getMdInlineCodeSx(theme)}>
                            {children}
                        </Box>
                    );
                }

                const customBackground = isDark
                    ? theme.palette.background.paper
                    : theme.palette.grey[50];

                const cleanTheme = isDark
                    ? createCleanTheme(oneDark, theme.palette.background.paper)
                    : createCleanTheme(oneLight, theme.palette.grey[50]);

                if (isSqlCodeBlock(className, codeString)) {
                    return (
                        <ChatSqlCodeBlock
                            code={codeString}
                            language={language}
                            isDark={isDark}
                            syntaxTheme={cleanTheme}
                            customBackground={customBackground}
                            theme={theme}
                            props={props}
                        />
                    );
                }

                return (
                    <Box sx={{
                        ...getMdCodeBlockWrapperSx(theme),
                        position: 'relative',
                    }}>
                        <SyntaxHighlighter
                            style={cleanTheme}
                            language={language || 'text'}
                            PreTag="div"
                            customStyle={getMdCodeBlockCustomStyle(
                                customBackground,
                            )}
                            {...props}
                        >
                            {codeString}
                        </SyntaxHighlighter>
                        <Box sx={getCodeBlockButtonGroupSx()}>
                            <CopyCodeButton code={codeString} theme={theme} />
                        </Box>
                    </Box>
                );
            },
            pre: ({ children }: { children?: React.ReactNode }) => (
                <>{children}</>
            ),
            strong: ({ children }: { children?: React.ReactNode }) => (
                <Box component="strong" sx={sxMdStrong}>
                    {children}
                </Box>
            ),
            em: ({ children }: { children?: React.ReactNode }) => (
                <Box component="em" sx={sxMdEm}>
                    {children}
                </Box>
            ),
            a: ({
                href,
                children,
            }: {
                href?: string;
                children?: React.ReactNode;
            }) => {
                const safeHref =
                    href && /^(https?:\/\/|mailto:)/i.test(href)
                        ? href
                        : undefined;
                return safeHref ? (
                    <Box
                        component="a"
                        href={safeHref}
                        target="_blank"
                        rel="noopener noreferrer"
                        sx={getMdLinkSx(theme)}
                    >
                        {children}
                    </Box>
                ) : (
                    children
                );
            },
            blockquote: ({ children }: { children?: React.ReactNode }) => (
                <Box component="blockquote" sx={getMdBlockquoteSx(theme)}>
                    {children}
                </Box>
            ),
            // Wrap the rendered <table> in a horizontally scrollable
            // container. Without this the table inherits the bubble's
            // ~92% maxWidth and clips its right-side columns; MCP tool
            // payloads (alerts, query rows, etc.) are routinely wider
            // than the chat panel.
            table: ({ children }: { children?: React.ReactNode }) => (
                <Box
                    data-testid="chat-table-container"
                    sx={getMdTableContainerSx()}
                >
                    <Box component="table" sx={getMdTableSx(theme)}>
                        {children}
                    </Box>
                </Box>
            ),
        }),
        [isDark, theme],
    );

    // Render tool activity chips
    const renderToolActivity = () => {
        if (!message.activity || message.activity.length === 0) {
            return null;
        }
        return (
            <Box sx={sxToolChipsRow}>
                {message.activity.map((tool, idx) => (
                    <Chip
                        key={`${tool.name}-${idx}`}
                        label={getToolDisplayName(tool.name)}
                        size="small"
                        color={
                            tool.status === 'error'
                                ? 'warning'
                                : tool.status === 'completed'
                                    ? 'success'
                                    : 'primary'
                        }
                        variant="outlined"
                        sx={sxToolChip}
                    />
                ))}
            </Box>
        );
    };

    // Format an ISO timestamp for display (includes date for old chat context)
    const formatTimestamp = (ts: string): string => {
        const date = new Date(ts);
        return date.toLocaleString(undefined, {
            month: 'short',
            day: 'numeric',
            year: 'numeric',
            hour: '2-digit',
            minute: '2-digit',
        });
    };

    const renderMarkdown = (text: string) => (
        <ReplyTargetsContext.Provider value={replyTargets}>
            <ReactMarkdown
                remarkPlugins={[remarkGfm]}
                components={markdownComponents as Record<string, React.ComponentType>}
            >
                {text}
            </ReactMarkdown>
        </ReplyTargetsContext.Provider>
    );

    // Error message rendering, after any text the model wrote first
    if (message.isError) {
        const { modelText, errorText } = splitErrorContent(message.content);
        return (
            <Box sx={getMessageContainerSx('assistant')}>
                {modelText && (
                    <Box sx={getAssistantBubbleSx(theme)}>
                        {renderMarkdown(modelText)}
                    </Box>
                )}
                <Box sx={{
                    ...getErrorBubbleSx(theme),
                    ...(modelText ? sxErrorAfterReply : {}),
                }}>
                    <Typography sx={getErrorTextSx(theme)}>
                        {errorText}
                    </Typography>
                </Box>
                {message.timestamp && (
                    <Typography variant="body2" sx={sxTimestamp}>
                        {formatTimestamp(message.timestamp)}
                    </Typography>
                )}
            </Box>
        );
    }

    // System message rendering
    if (message.role === 'system') {
        return (
            <Box sx={getMessageContainerSx('system')}>
                <Box sx={getSystemBubbleSx(theme)}>
                    <Typography sx={getSystemTextSx(theme)}>
                        {textContent}
                    </Typography>
                </Box>
            </Box>
        );
    }

    // User message rendering
    if (message.role === 'user') {
        return (
            <Box sx={getMessageContainerSx('user')}>
                <Box sx={getUserBubbleSx(theme)}>
                    <Typography sx={getUserTextSx}>{textContent}</Typography>
                </Box>
                {message.timestamp && (
                    <Typography variant="body2" sx={sxTimestamp}>
                        {formatTimestamp(message.timestamp)}
                    </Typography>
                )}
            </Box>
        );
    }

    // Assistant message rendering with markdown
    return (
        <Box sx={getMessageContainerSx('assistant')}>
            <Box
                sx={getAssistantBubbleSx(theme)}
                data-testid="chat-assistant-bubble"
            >
                {renderMarkdown(textContent)}
                {renderToolActivity()}
            </Box>
            {message.timestamp && (
                <Typography variant="body2" sx={sxTimestamp}>
                    {formatTimestamp(message.timestamp)}
                </Typography>
            )}
        </Box>
    );
};

export default ChatMessage;
