import { describe, it, expect } from 'vitest';
import { render, screen } from '@testing-library/react';
import { BlacklistedChip } from './BlacklistedChip';

describe('BlacklistedChip', () => {
  it('is not an interactive control', () => {
    render(<BlacklistedChip />);
    expect(screen.queryByRole('button')).not.toBeInTheDocument();
    expect(screen.queryByRole('option')).not.toBeInTheDocument();
  });
});
